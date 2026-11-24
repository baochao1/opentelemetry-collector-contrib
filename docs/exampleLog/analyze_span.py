# -*- coding: utf-8 -*-
"""深挖单个 span 的完整属性、时间字段、usage 细节"""
import json
import sys

path = sys.argv[1] if len(sys.argv) > 1 else "trace.txt"

def get_val(v):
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

spans = []
with open(path, encoding="utf-8") as f:
    for line in f:
        line = line.strip()
        if not line:
            continue
        doc = json.loads(line)
        for rs in doc.get("resourceSpans", []):
            for ss in rs.get("scopeSpans", []):
                for sp in ss.get("spans", []):
                    spans.append(sp)

print(f"共 {len(spans)} 个 span\n")

# 取第一个 span 完整展示
sp = spans[0]
print("=== span[0] 完整字段 ===")
for k, v in sp.items():
    if k == "attributes":
        continue
    print(f"  {k} = {json.dumps(v, ensure_ascii=False)[:200]}")

print("\n=== span[0] 全部属性（完整值，截断长值） ===")
for kv in sp.get("attributes", []):
    v = get_val(kv["value"])
    vs = json.dumps(v, ensure_ascii=False)
    if len(vs) > 300:
        vs = vs[:300] + f"...(len={len(vs)})"
    print(f"  {kv['key']} = {vs}")

print("\n=== 各 span 时间与耗时对比 ===")
for i, s in enumerate(spans):
    st = int(s.get("startTimeUnixNano", 0)) / 1e9
    et = int(s.get("endTimeUnixNano", 0)) / 1e9
    attrs = {kv["key"]: get_val(kv["value"]) for kv in s.get("attributes", [])}
    cs = attrs.get("langfuse.observation.completion_start_time", "")
    print(f"  span[{i}] {s.get('name')} dur={et-st:.3f}s trace={s.get('traceId','')[:16]} span={s.get('spanId','')[:12]} parent={s.get('parentSpanId','')[:12] or '-'} completion_start={cs}")

print("\n=== usage_details 全量对比 ===")
for i, s in enumerate(spans):
    attrs = {kv["key"]: get_val(kv["value"]) for kv in s.get("attributes", [])}
    print(f"  span[{i}]: {attrs.get('langfuse.observation.usage_details')}")

print("\n=== output 对比（截断） ===")
for i, s in enumerate(spans):
    attrs = {kv["key"]: get_val(kv["value"]) for kv in s.get("attributes", [])}
    out = attrs.get("langfuse.observation.output")
    os_ = json.dumps(out, ensure_ascii=False) if not isinstance(out, str) else out
    print(f"  span[{i}]: {os_[:200]}")

print("\n=== input 消息结构（span[0] 第一条与最后一条消息） ===")
inp = None
for kv in spans[0].get("attributes", []):
    if kv["key"] == "langfuse.observation.input":
        inp = get_val(kv["value"])
if inp:
    msgs = inp if isinstance(inp, list) else [inp]
    msgs = [m if isinstance(m, dict) else {"raw": str(m)[:200]} for m in msgs]
    print(f"  消息数: {len(msgs)}")
    for m in (msgs[:1] + msgs[-1:]):
        ms = json.dumps(m, ensure_ascii=False)
        print(f"  role={m.get('role')} len={len(ms)}: {ms[:400]}")
