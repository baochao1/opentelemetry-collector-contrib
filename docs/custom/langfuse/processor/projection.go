package langfuseprocessor

import (
	"encoding/json"
	"strings"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

// SourceConfig selects the upstream attributes used to populate shared v1 fields.
type SourceConfig struct {
	Platform   string            `mapstructure:"platform"`
	Namespace  string            `mapstructure:"namespace"`
	Attributes map[string]string `mapstructure:"attributes"`
}

var onlineAttributes = map[string]string{
	"workspace.id":   metadata + "workspace_id",
	"run.id":         metadata + "run_id",
	"agent.id":       metadata + "agent_id",
	"agent.name":     metadata + "agent_name",
	"model.provider": metadata + "ls_provider",
}

// projectV1 writes normalized fields that Langfuse has no native slot for.
func (source SourceConfig) projectV1(span, base ptrace.Span, kind string) {
	attrs := span.Attributes()
	fields := map[string]any{"schema_version": "1.0", "kind": kind}
	upstream := base.Attributes()
	originalTrace := attribute(upstream, metadata+"original_otel_trace_id")
	if originalTrace == "" {
		originalTrace = base.TraceID().String()
	}
	identity := map[string]any{"original_trace_id": originalTrace}
	if source.Platform != "" {
		identity["platform"] = source.Platform
	}
	if source.Namespace != "" {
		identity["namespace"] = source.Namespace
	}
	if kind == "llm" {
		originalSpan := attribute(upstream, metadata+"original_otel_span_id")
		if originalSpan == "" {
			originalSpan = base.SpanID().String()
		}
		identity["original_span_id"] = originalSpan
	}
	fields["source"] = identity
	mapping := source.Attributes
	if mapping == nil {
		mapping = onlineAttributes
	}
	for path, key := range mapping {
		group, field, ok := strings.Cut(path, ".")
		if !ok || group == "source" || (kind != "llm" && group == "model") {
			continue
		}
		value, exists := upstream.Get(key)
		if !exists || value.Type() == pcommon.ValueTypeEmpty || (value.Type() == pcommon.ValueTypeStr && value.Str() == "") {
			continue
		}
		section, ok := fields[group].(map[string]any)
		if !ok {
			section = map[string]any{}
			fields[group] = section
		}
		section[field] = value.AsRaw()
	}
	if kind == "tool_request" {
		fields["status"] = "requested"
		tool := map[string]any{"name": attribute(attrs, metadata+"tool_name"), "protocol": "unknown", "execution_status": "unknown"}
		if id := attribute(attrs, metadata+"tool_call_id"); id != "" {
			tool["call_id"] = id
		}
		fields["tool"] = tool
	} else {
		if status := attribute(attrs, metadata+"model_status"); status != "" {
			fields["status"] = status
			if attribute(attrs, metadata+"status_source") == "inferred_from_response" {
				fields["evidence"] = map[string]any{"status": map[string]string{"kind": "inferred", "method": "inferred_from_response"}}
			}
		}
		if span.StartTimestamp() != 0 && span.EndTimestamp() >= span.StartTimestamp() {
			fields["duration_ms"] = float64(span.EndTimestamp()-span.StartTimestamp()) / 1e6
		}
		if t, err := time.Parse(time.RFC3339Nano, attribute(attrs, observation+"completion_start_time")); err == nil && span.StartTimestamp() != 0 && !t.Before(span.StartTimestamp().AsTime()) && !t.After(span.EndTimestamp().AsTime()) {
			fields["llm"] = map[string]any{"ttft_ms": float64(t.Sub(span.StartTimestamp().AsTime())) / float64(time.Millisecond)}
		}
		var output map[string]any
		if json.Unmarshal([]byte(attribute(attrs, observation+"output")), &output) == nil {
			if extra, ok := output["additional_kwargs"].(map[string]any); ok {
				if reason, ok := extra["reasoning_content"].(string); ok && reason != "" {
					llm, ok := fields["llm"].(map[string]any)
					if !ok {
						llm = map[string]any{}
						fields["llm"] = llm
					}
					llm["reasoning_present"] = true
				}
			}
		}
		var buckets map[string]int64
		if json.Unmarshal([]byte(attribute(attrs, observation+"usage_details")), &buckets) == nil && len(buckets) > 0 {
			usage := map[string]any{}
			for _, direction := range []string{"input", "output"} {
				if base, ok := buckets[direction]; ok {
					for name, value := range buckets {
						if strings.HasPrefix(name, direction+"_") {
							base += value
						}
					}
					usage[direction+"_tokens"] = base
				}
			}
			if ratio, ok := attrs.Get(metadata + "cache_read_ratio"); ok {
				usage["cache_read_ratio"] = ratio.Double()
			}
			fields["usage"] = usage
		}
	}
	if encoded, err := json.Marshal(fields); err == nil {
		attrs.PutStr(metadata+"v1", string(encoded))
		if model, ok := fields["model"].(map[string]any); ok {
			if provider, ok := model["provider"].(string); ok && provider == attribute(attrs, metadata+"ls_provider") {
				attrs.Remove(metadata + "ls_provider")
			}
		}
	}
}
