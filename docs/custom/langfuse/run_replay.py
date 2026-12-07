"""Reconstruct standalone Agent generations from archived Collector JSONL files."""
import argparse
from collections import Counter, defaultdict
from datetime import datetime, timezone
import hashlib
import json
import re
from pathlib import Path
from http.client import HTTPConnection, HTTPSConnection, HTTPException
from urllib.parse import urlsplit
import gzip
import time

OBS = "langfuse.observation."
META = OBS + "metadata."


def digest(*parts):
    return hashlib.sha256(json.dumps(parts, ensure_ascii=False, separators=(",", ":")).encode()).hexdigest()


def decode(value):
    try:
        return json.loads(value)
    except (ValueError, TypeError):
        return None


def trace_input_preview(raw):
    messages = decode(raw)
    if not isinstance(messages, list):
        return raw or "null"
    for message in reversed(messages):
        if not isinstance(message, dict) or message.get("role") != "user":
            continue
        content = message.get("content")
        if isinstance(content, str) and content.strip() or isinstance(content, (dict, list)) and content:
            return json.dumps(content, ensure_ascii=False, separators=(",", ":"))
    return "null"


def trace_output_preview(raw):
    output = decode(raw)
    if not isinstance(output, dict) or not isinstance(output.get("tool_calls"), list) or not output["tool_calls"]:
        return raw or "null"
    content = output.get("content")
    if isinstance(content, str) and content.strip():
        return content
    names = []
    for call in output["tool_calls"]:
        if not isinstance(call, dict):
            continue
        function = call.get("function")
        name = call.get("name") or (function.get("name") if isinstance(function, dict) else None)
        if isinstance(name, str) and name:
            names.append(name)
    return "Tool calls: " + ", ".join(names) if names else "Tool calls"


COMPACTION_MARKER = re.compile(r"\n\.\.\. \[tool result compacted: ([0-9]+) chars omitted\] \.\.\.\n")


def is_compacted_version(short, full):
    if not isinstance(short, str) or not isinstance(full, str):
        return False
    markers = list(COMPACTION_MARKER.finditer(short))
    if len(markers) != 1:
        return False
    marker = markers[0]
    prefix, suffix = short[:marker.start()], short[marker.end():]
    return (int(marker[1]) > 0
            and len(full) == len(prefix) + int(marker[1]) + len(suffix)
            and full.startswith(prefix) and full.endswith(suffix))


class Evidence:
    def __init__(self):
        self.calls = defaultdict(dict)
        self.results = defaultdict(dict)
        self.origin_calls = defaultdict(set)

    def observe(self, context, origin, timestamp, messages, calls):
        if not context:
            return
        for call in calls:
            if not isinstance(call, dict) or not call.get("id"):
                continue
            function = call.get("function") or {}
            name = call.get("name") or function.get("name")
            args = call.get("args", function.get("arguments"))
            if isinstance(args, str) and decode(args) is not None:
                args = decode(args)
            if name:
                self.calls[context, call["id"]][origin] = name, args
                self.origin_calls[context, origin].add(call["id"])
        for message in messages:
            if not isinstance(message, dict) or message.get("role") != "tool":
                continue
            call_id = message.get("tool_call_id")
            if not call_id or "content" not in message:
                continue
            key = context, call_id
            item = (timestamp, origin, message["content"])
            variants = self.results[key]
            content_key = digest(item[2])
            if content_key not in variants or item[:2] < variants[content_key][:2]:
                variants[content_key] = item

    def resolve_result(self, key):
        candidates = list(self.results.get(key, {}).values())
        if len(candidates) == 1:
            return candidates[0]
        for candidate in candidates:
            if all(other is candidate or is_compacted_version(other[2], candidate[2])
                   for other in candidates):
                return candidate
        return None

    def result_diagnostics(self):
        diagnostics = {
            "conflicting result keys": 0,
            "unpaired history keys": 0,
            "ambiguous request keys": 0,
        }
        for key in self.results:
            owners = self.calls.get(key, {})
            if not owners:
                diagnostics["unpaired history keys"] += 1
            elif len(owners) > 1:
                diagnostics["ambiguous request keys"] += 1
            elif self.resolve_result(key) is None:
                diagnostics["conflicting result keys"] += 1
        return diagnostics

    def matches(self, context, origin):
        for call_id in sorted(self.origin_calls.get((context, origin), ())):
            owners = self.calls[context, call_id]
            if len(owners) != 1:
                continue
            result = self.resolve_result((context, call_id))
            if result:
                timestamp, source, content = result
                yield call_id, *owners[origin], content, source, timestamp


def attrs(span):
    return {a["key"]: a["value"].get("stringValue") for a in span.get("attributes", [])}


def put(span, fields):
    keep = [a for a in span.get("attributes", []) if a["key"] not in fields]
    for key, value in fields.items():
        keep.append({"key": key, "value": {"stringValue": value}})
    span["attributes"] = keep


def batches(files):
    for path in files:
        with path.open(encoding="utf-8-sig") as stream:
            for line in stream:
                if line.strip():
                    yield json.loads(line)


def scopes(batch):
    for resource in batch["resourceSpans"]:
        yield from resource["scopeSpans"]


class Exporter:
    def __init__(self, endpoint):
        url = urlsplit(endpoint)
        if url.scheme not in {"http", "https"} or not url.hostname:
            raise ValueError("Expected an HTTP(S) OTLP endpoint")
        connection = HTTPSConnection if url.scheme == "https" else HTTPConnection
        self.connection = connection(url.hostname, url.port, timeout=120)
        self.path = url.path or "/"

    def send(self, batch):
        payload = gzip.compress(json.dumps(batch, ensure_ascii=False).encode(), compresslevel=1)
        for attempt in range(4):
            try:
                self.connection.request("POST", self.path, payload,
                                        {"Content-Type": "application/json", "Content-Encoding": "gzip"})
                response = self.connection.getresponse()
                body = response.read()
                if response.status >= 500 or response.status in (429, 408):
                    raise ConnectionError(f"collector returned HTTP {response.status}")
                if response.status != 200:
                    raise RuntimeError(f"collector returned HTTP {response.status}")
                if body and int(json.loads(body).get("partialSuccess", {}).get("rejectedSpans", 0)):
                    raise RuntimeError("collector rejected spans")
                return
            except (OSError, HTTPException):
                self.connection.close()
                if attempt == 3:
                    raise
                time.sleep(2 ** attempt)

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("--endpoint", help="OTLP/HTTP JSON receiver; omit for dry-run")
    parser.add_argument("--namespace", default="online-agent-default")
    parser.add_argument("--replay-id", help="Replay batch ID; defaults to the current UTC timestamp")
    parser.add_argument("--allow-remote", action="store_true", help="Allow a non-local endpoint")
    parser.add_argument("--confirm", action="store_true", help="Confirm sending to the displayed endpoint")
    args = parser.parse_args()
    replay_id = args.replay_id
    if replay_id is None:
        seconds, nanoseconds = divmod(time.time_ns(), 1_000_000_000)
        utc = datetime.fromtimestamp(seconds, timezone.utc)
        replay_id = f"{utc:%Y-%m-%dT%H:%M:%S}.{nanoseconds:09d}Z"
    if not replay_id.strip():
        parser.error("--replay-id must not be blank")
    if args.endpoint:
        try:
            url = urlsplit(args.endpoint)
            port = url.port
        except ValueError as error:
            parser.error(str(error))
        if url.scheme not in {"http", "https"} or not url.hostname or url.username is not None:
            parser.error("expected an HTTP(S) OTLP endpoint without embedded credentials")
        if port == 0:
            parser.error("endpoint port must be nonzero")
        print(f"Target endpoint: {args.endpoint}", flush=True)
        if url.hostname not in {"127.0.0.1", "localhost"} and not args.allow_remote:
            parser.error("non-local endpoint requires --allow-remote")
        if not args.confirm:
            parser.error("sending to this endpoint requires --confirm")
    files = sorted(args.directory.glob("*.json"))
    if not files:
        parser.error("no JSON logs found")
    evidence = Evidence()
    parents = set()
    seen = set()
    runs_by_span = {}
    for batch in batches(files):
        for scope in scopes(batch):
            for s in scope["spans"]:
                identity = s["traceId"], s["spanId"]
                a = attrs(s)
                run = a.get(META+"run_id")
                if run:
                    run_key = a.get(META+"workspace_id"), run
                    if runs_by_span.setdefault(s["spanId"], run_key) != run_key:
                        parser.error(f"spanId {s['spanId']} occurs in multiple runs")
                if identity in seen:
                    continue
                seen.add(identity)
                if s.get("parentSpanId"):
                    parents.add((s["traceId"], s["parentSpanId"]))
    def context(s, a):
        run, tenant = a.get(META+"run_id"), a.get(META+"workspace_id")
        if run and tenant and not s.get("parentSpanId") and (s["traceId"], s["spanId"]) not in parents:
            return tenant, run
    seen.clear()
    boundaries = {}
    for batch in batches(files):
        for scope in scopes(batch):
            for s in scope["spans"]:
                identity = s["traceId"], s["spanId"]
                if identity in seen:
                    continue
                seen.add(identity)
                a = attrs(s)
                generation = a.get(OBS+"type") == "generation"
                group = context(s, a) if generation else None
                key = group or identity[0]
                start = int(s["startTimeUnixNano"])
                end = int(s.get("endTimeUnixNano", start))
                first = ((start, not generation, identity), a.get(OBS+"input"))
                last = ((end, generation, start, identity), a.get(OBS+"output"))
                if key in boundaries:
                    previous_first, previous_last = boundaries[key]
                    first = min(first, previous_first, key=lambda item: item[0])
                    last = max(last, previous_last, key=lambda item: item[0])
                boundaries[key] = first, last
                if not generation:
                    continue
                messages = decode(a.get(OBS+"input"))
                output = decode(a.get(OBS+"output"))
                evidence.observe(context(s, a), "/".join(identity), int(s["startTimeUnixNano"]),
                                 messages if isinstance(messages, list) else [],
                                 output.get("tool_calls", []) or [] if isinstance(output, dict) else [])
    seen.clear()
    counts = Counter()
    traces = set()
    emitted_roots = set()
    exporter = Exporter(args.endpoint) if args.endpoint else None
    for batch in batches(files):
        for scope in scopes(batch):
            spans = []
            for s in scope["spans"]:
                identity = s["traceId"], s["spanId"]
                if identity in seen:
                    continue
                seen.add(identity)
                spans.append(s)
                a = attrs(s)
                group = context(s, a) if a.get(OBS+"type") == "generation" else None
                first, last = boundaries[group or identity[0]]
                fields = {"langfuse.trace.input": trace_input_preview(first[1]),
                          "langfuse.trace.output": trace_output_preview(last[1]),
                          META+"replay_batch": replay_id}
                if not group:
                    s["traceId"] = digest("langfuse-replay-trace-v1", args.namespace, replay_id, identity[0])[:32]
                    put(s, fields)
                if group:
                    s["traceId"] = digest("langfuse-run-v1", args.namespace, replay_id, *group)[:32]
                    s["spanId"] = digest("langfuse-span-v1", s["traceId"], *identity)[:16]
                    name = "Agent · " + (a.get(META+"agent_name") or "default")
                    fields.update({"langfuse.trace.name": name, "langfuse.trace.metadata.run_id": group[1]})
                    root_id = digest("langfuse-replay-root-v1", s["traceId"])[:16]
                    if s["traceId"] not in emitted_roots:
                        root = {"traceId": s["traceId"], "spanId": root_id, "name": name, "kind": 1,
                                "startTimeUnixNano": str(first[0][0]), "endTimeUnixNano": str(last[0][0])}
                        put(root, {**fields, OBS+"type": "agent",
                                   OBS+"input": first[1] if first[1] is not None else "null",
                                   OBS+"output": last[1] if last[1] is not None else "null",
                                   META+"source": "archive_run_root", META+"run_id": group[1],
                                   META+"workspace_id": group[0], META+"time_source": "observed_run_bounds"})
                        for target, key in (("langfuse.user.id", "user_id"), ("langfuse.session.id", "thread_id"),
                                            ("langfuse.trace.metadata.agent_id", "agent_id")):
                            if value := a.get(META+key):
                                put(root, {target: value})
                        spans.insert(len(spans)-1, root)
                        emitted_roots.add(s["traceId"])
                        counts["agent"] += 1
                    s["parentSpanId"] = root_id
                    put(s, {META+"original_otel_trace_id": identity[0], META+"original_otel_span_id": identity[1],
                            META+"replay_batch": replay_id})
                    for cid, tool, params, result, source, timestamp in evidence.matches(group, "/".join(identity)):
                        request_time = str(s.get("endTimeUnixNano", s["startTimeUnixNano"]))
                        child = {"traceId": s["traceId"], "spanId": digest("result", s["traceId"], cid)[:16],
                                 "name": tool, "kind": 1, "parentSpanId": root_id, "startTimeUnixNano": request_time,
                                 "endTimeUnixNano": request_time}
                        put(child, {OBS+"type": "tool", OBS+"input": json.dumps(params, ensure_ascii=False),
                                    OBS+"output": json.dumps(result, ensure_ascii=False), META+"tool_call_id": cid,
                                    META+"run_id": group[1], META+"workspace_id": group[0],
                                    META+"source": "generation_input", META+"status": "result_observed",
                                    META+"time_source": "request_generation_end", META+"replay_batch": replay_id,
                                    META+"result_observed_time_unix_nano": str(timestamp),
                                    META+"request_source": "/".join(identity),
                                    META+"result_source": source, META+"request_observation_id": s["spanId"]})
                        spans.append(child)
                        counts["tool"] += 1
                traces.add(s["traceId"])
                counts[a.get(OBS+"type") or "span"] += 1
            scope["spans"] = spans
        if exporter and any(scope['spans'] for scope in scopes(batch)):
            exporter.send(batch)
    if exporter:
        exporter.connection.close()
    print(dict(counts), "traces", len(traces), evidence.result_diagnostics(),
          "replay_batch", replay_id, "trace_id_prefixes", sorted({trace[:12] for trace in traces}))


if __name__ == "__main__":
    main()
