# -*- coding: utf-8 -*-
"""查找 error_message / error_code / tool_calls / reasoning 上下文"""
import re

with open("trace.txt", encoding="utf-8") as f:
    content = f.read()

idx = content.find("error_message")
print("ERROR_MSG_CTX:", content[max(0, idx - 300):idx + 150].replace("\n", " "))
print()

idx2 = content.find("error_code")
print("ERROR_CODE_CTX:", content[max(0, idx2 - 200):idx2 + 100].replace("\n", " "))
print()

# tool_calls 样例（在转义 JSON 里）
m = re.search(r'tool_calls\\": \[.{0,500}', content)
if m:
    print("TOOLCALLS:", m.group(0)[:500])
print()

# reasoning_content 出现位置归类：在 input 里还是 output 里
print("reasoning_content 出现次数:", content.count("reasoning_content"))
print("tool_calls 出现次数:", content.count("tool_calls"))
print("input_cache_read 出现次数:", content.count("input_cache_read"))
print("output_reasoning 出现次数:", content.count("output_reasoning"))
print("completion_start_time 出现次数:", content.count("completion_start_time"))
print("usage_details 出现次数:", content.count("usage_details"))
