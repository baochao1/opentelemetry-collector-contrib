# -*- coding: utf-8 -*-
"""分析 OTLP trace JSON：统计 span 名称、属性 key、事件、状态等"""
import json
import sys
from collections import Counter, defaultdict

path = sys.argv[1] if len(sys.argv) > 1 else "trace.txt"

span_names = Counter()
attr_keys = Counter()          # span 级属性
res_attr_keys = Counter()      # resource 级属性
scope_names = Counter()
status_codes = Counter()
event_names = Counter()
kind_counter = Counter()
span_count = 0
samples = {}                   # attr key -> 首个样例值
genai_samples = defaultdict(dict)  # span name -> genai 属性样例

def get_val(v):
    """OTLP anyvalue -> python value"""
    for k in ("stringValue", "intValue", "doubleValue", "boolValue"):
        if k in v:
            return v[k]
    if "arrayValue" in v:
        return [get_val(x) for x in v["arrayValue"].get("values", [])]
    if "kvlistValue" in v:
        return {kv["key"]: get_val(kv["value"]) for kv in v["kvlistValue"].get("values", [])}
    if "bytesValue" in v:
        return v["bytesValue"]
    return None

with open(path, encoding="utf-8") as f:
    for lineno, line in enumerate(f, 1):
        line = line.strip()
        if not line:
            continue
        doc = json.loads(line)
        for rs in doc.get("resourceSpans", []):
            res = rs.get("resource", {})
            for kv in res.get("attributes", []):
                res_attr_keys[kv["key"]] += 1
                if kv["key"] not in samples:
                    samples[kv["key"]] = ("resource", get_val(kv["value"]))
            for ss in rs.get("scopeSpans", []):
                scope = ss.get("scope", {})
                scope_names[scope.get("name", "<none>")] += 1
                for sp in ss.get("spans", []):
                    span_count += 1
                    span_names[sp.get("name", "<none>")] += 1
                    kind_counter[sp.get("kind", 0)] += 1
                    st = sp.get("status", {})
                    status_codes[st.get("code", 0)] += 1
                    for kv in sp.get("attributes", []):
                        k = kv["key"]
                        attr_keys[k] += 1
                        v = get_val(kv["value"])
                        if k not in samples:
                            samples[k] = (sp.get("name", "<none>"), v)
                        if k.startswith("genai") or k.startswith("llm") or k.startswith("openinference") or k.startswith("traceloop"):
                            genai_samples[sp.get("name", "<none>")][k] = v
                    for ev in sp.get("events", []):
                        event_names[ev.get("name", "<none>")] += 1

print(f"=== 总 span 数: {span_count} ===\n")
print("--- span 名称 (top 40) ---")
for n, c in span_names.most_common(40):
    print(f"  {c:5d}  {n}")
print("\n--- span kind ---")
for k, c in kind_counter.most_common():
    print(f"  kind={k}: {c}")
print("\n--- status code ---")
for k, c in status_codes.most_common():
    print(f"  code={k}: {c}")
print("\n--- scope 名称 ---")
for n, c in scope_names.most_common(10):
    print(f"  {c:5d}  {n}")
print("\n--- resource 属性 ---")
for k, c in res_attr_keys.most_common(30):
    v = samples.get(k, ("", None))[1]
    vs = str(v)[:120]
    print(f"  {c:5d}  {k} = {vs}")
print(f"\n--- span 属性 (共 {len(attr_keys)} 个 key, top 80) ---")
for k, c in attr_keys.most_common(80):
    src, v = samples.get(k, ("", None))
    vs = str(v)[:150].replace("\n", "\\n")
    print(f"  {c:5d}  {k} = {vs}")
print("\n--- 事件名称 ---")
for n, c in event_names.most_common(20):
    print(f"  {c:5d}  {n}")
