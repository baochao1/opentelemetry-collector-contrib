# -*- coding: utf-8 -*-
"""定位 Connection reset / error_message 的真实位置（处理多层转义）"""
import json

with open("trace.txt", encoding="utf-8") as f:
    lines = f.readlines()

def get_val(v):
    for k in ("stringValue", "intValue", "doubleValue", "boolValue"):
        if k in v:
            return v[k]
    if "kvlistValue" in v:
        return {kv["key"]: get_val(kv["value"]) for kv in v["kvlistValue"].get("values", [])}
    return None

def walk(obj, path=""):
    """递归找包含 error_message / Connection reset 的字符串值"""
    hits = []
    if isinstance(obj, dict):
        for k, v in obj.items():
            hits += walk(v, f"{path}.{k}")
    elif isinstance(obj, list):
        for i, v in enumerate(obj):
            hits += walk(v, f"{path}[{i}]")
    elif isinstance(obj, str):
        if "Connection reset" in obj or "error_message" in obj:
            hits.append((path, obj))
    return hits

for li, line in enumerate(lines, 1):
    line = line.strip()
    if not line:
        continue
    doc = json.loads(line)
    for hit in walk(doc):
        path, s = hit
        # 找到字符串内 Connection reset 的位置，展示上下文
        pos = s.find("Connection reset")
        if pos < 0:
            pos = s.find("error_message")
        ctx = s[max(0, pos - 350):pos + 120]
        print(f"--- 行{li} 路径: {path[:150]}")
        print(ctx)
        print()
