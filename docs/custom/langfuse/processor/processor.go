package langfuseprocessor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processorhelper"
)

const observation = "langfuse.observation."
const metadata = observation + "metadata."

type Config struct {
	Source          SourceConfig `mapstructure:"source"`
	Grouping        Grouping     `mapstructure:"grouping"`
	RealtimeTraceIO bool         `mapstructure:"realtime_trace_io"`
}

type Grouping struct {
	Mode            string `mapstructure:"mode"`
	Namespace       string `mapstructure:"namespace"`
	RunAttribute    string `mapstructure:"run_attribute"`
	TenantAttribute string `mapstructure:"tenant_attribute"`
}

func (c *Config) Validate() error {
	g := c.Grouping
	if g != (Grouping{}) && (g.Mode != "standalone_generations" || strings.TrimSpace(g.Namespace) == "" || strings.TrimSpace(g.RunAttribute) == "" || strings.TrimSpace(g.TenantAttribute) == "") {
		return errors.New("grouping requires mode standalone_generations, namespace, run_attribute and tenant_attribute")
	}
	return nil
}

func NewFactory() processor.Factory {
	return processor.NewFactory(component.MustNewType("langfuse_tree"), func() component.Config { return &Config{} },
		processor.WithTraces(createTraces, component.StabilityLevelDevelopment))
}

func createTraces(ctx context.Context, settings processor.Settings, config component.Config, next consumer.Traces) (processor.Traces, error) {
	cfg := config.(*Config)
	state := realtimeTraceIO{}
	return processorhelper.NewTraces(ctx, settings, config, next, func(_ context.Context, traces ptrace.Traces) (ptrace.Traces, error) {
		cfg.normalize(traces)
		if cfg.RealtimeTraceIO {
			state.project(traces)
		}
		return traces, nil
	}, processorhelper.WithCapabilities(consumer.Capabilities{MutatesData: true}))
}

type spanIdentity struct {
	trace pcommon.TraceID
	span  pcommon.SpanID
}

type toolCall struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Args     json.RawMessage `json:"args"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

func attribute(attrs pcommon.Map, key string) string {
	if value, ok := attrs.Get(key); ok && value.Type() == pcommon.ValueTypeStr {
		return value.Str()
	}
	return ""
}

func digest(parts ...string) [32]byte {
	encoded, _ := json.Marshal(parts)
	return sha256.Sum256(encoded)
}

func realtimeRootID(traceID pcommon.TraceID) pcommon.SpanID {
	hash := digest("langfuse-realtime-root-v1", traceID.String())
	return pcommon.SpanID(hash[:8])
}

func (c *Config) normalize(traces ptrace.Traces) {
	existing := make(map[spanIdentity]struct{}, traces.SpanCount())
	hasChildren := make(map[spanIdentity]struct{})
	resources := traces.ResourceSpans()
	for i := 0; i < resources.Len(); i++ {
		scopes := resources.At(i).ScopeSpans()
		for j := 0; j < scopes.Len(); j++ {
			spans := scopes.At(j).Spans()
			for k := 0; k < spans.Len(); k++ {
				span := spans.At(k)
				existing[spanIdentity{span.TraceID(), span.SpanID()}] = struct{}{}
				if !span.ParentSpanID().IsEmpty() {
					hasChildren[spanIdentity{span.TraceID(), span.ParentSpanID()}] = struct{}{}
				}
			}
		}
	}
	for i := 0; i < resources.Len(); i++ {
		scopes := resources.At(i).ScopeSpans()
		for j := 0; j < scopes.Len(); j++ {
			spans := scopes.At(j).Spans()
			count := spans.Len()
			for k := 0; k < count; k++ {
				span := spans.At(k)
				if attribute(span.Attributes(), observation+"type") != "generation" || span.TraceID().IsEmpty() || span.SpanID().IsEmpty() {
					continue
				}
				if _, found := hasChildren[spanIdentity{span.TraceID(), span.SpanID()}]; !found {
					c.Grouping.apply(span)
				}
				_, hasChild := hasChildren[spanIdentity{span.TraceID(), span.SpanID()}]
				setGenerationTraceFields(span, !hasChild)
				if c.RealtimeTraceIO && !hasChild && span.ParentSpanID().IsEmpty() && attribute(span.Attributes(), metadata+"original_otel_span_id") == "" {
					populateRealtimeFallback(span.Attributes())
				}
				appendRequests(spans, span, existing, c.Source)
				c.Source.projectV1(span, span, "llm")
			}
		}
	}
}

func setGenerationTraceFields(span ptrace.Span, allowStandaloneIO bool) {
	attrs := span.Attributes()
	if !span.ParentSpanID().IsEmpty() && attribute(attrs, "langfuse.internal.as_root") != "true" {
		return
	}
	const trace = "langfuse.trace."
	if attribute(attrs, trace+"name") == "" {
		name := "模型调用"
		agent := strings.TrimSpace(attribute(attrs, metadata+"agent_name"))
		if agent == "" {
			agent = strings.TrimSpace(attribute(attrs, metadata+"agent_id"))
		}
		if agent != "" {
			name = "Agent · " + agent
		}
		attrs.PutStr(trace+"name", name)
	}
	if allowStandaloneIO && span.ParentSpanID().IsEmpty() {
		setStandaloneTraceIO(attrs)
	}
	// Langfuse v3 falls back to observation I/O for absent or empty trace I/O.
	// A JSON null payload suppresses that fallback while preserving observation I/O.
	for _, field := range []string{trace + "input", trace + "output"} {
		value, present := attrs.Get(field)
		if !present || value.Type() == pcommon.ValueTypeEmpty || (value.Type() == pcommon.ValueTypeStr && value.Str() == "") {
			attrs.PutStr(field, "null")
		}
	}
}

// setStandaloneTraceIO projects the request and reply of a root model call.
func setStandaloneTraceIO(attrs pcommon.Map) {
	for _, key := range []string{"run_id", "thread_id", "workspace_id", "agent_id", "agent_name"} {
		if strings.TrimSpace(attribute(attrs, metadata+key)) != "" {
			return
		}
	}
	if attribute(attrs, "langfuse.session.id") != "" {
		return
	}
	output := attribute(attrs, observation+"output")
	var reply struct {
		ToolCalls []json.RawMessage `json:"tool_calls"`
	}
	if json.Unmarshal([]byte(output), &reply) != nil || output == "null" || len(reply.ToolCalls) != 0 {
		return
	}
	var messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal([]byte(attribute(attrs, observation+"input")), &messages) != nil {
		return
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role != "user" || len(messages[i].Content) == 0 || string(messages[i].Content) == "null" {
			continue
		}
		for key, value := range map[string]string{
			"langfuse.trace.input":  string(messages[i].Content),
			"langfuse.trace.output": output,
		} {
			current, exists := attrs.Get(key)
			if !exists || current.Type() == pcommon.ValueTypeEmpty ||
				(current.Type() == pcommon.ValueTypeStr && strings.TrimSpace(current.Str()) == "") {
				attrs.PutStr(key, value)
			}
		}
		return
	}
}

func (g Grouping) apply(span ptrace.Span) {
	if g.Mode != "standalone_generations" || !span.ParentSpanID().IsEmpty() {
		return
	}
	attrs := span.Attributes()
	run, tenant := attribute(attrs, g.RunAttribute), attribute(attrs, g.TenantAttribute)
	if strings.TrimSpace(run) == "" || strings.TrimSpace(tenant) == "" {
		return
	}
	traceHash := digest("langfuse-run-v1", g.Namespace, tenant, run)
	traceID := pcommon.TraceID(traceHash[:16])
	if span.TraceID() == traceID {
		return
	}
	oldTrace, oldSpan := span.TraceID().String(), span.SpanID().String()
	spanHash := digest("langfuse-span-v1", traceID.String(), oldTrace, oldSpan)
	attrs.PutStr(metadata+"original_otel_trace_id", oldTrace)
	attrs.PutStr(metadata+"original_otel_span_id", oldSpan)
	span.SetTraceID(traceID)
	span.SetSpanID(pcommon.SpanID(spanHash[:8]))
}

func appendRequests(spans ptrace.SpanSlice, parent ptrace.Span, existing map[spanIdentity]struct{}, source SourceConfig) {
	parentAttrs := parent.Attributes()
	for _, key := range []string{"tool_call_requested", "tool_request_count", "tool_request_status", "tool_requests", "tool_request_names"} {
		parentAttrs.Remove(metadata + key)
	}
	var output struct {
		Calls []json.RawMessage `json:"tool_calls"`
	}
	if json.Unmarshal([]byte(attribute(parent.Attributes(), observation+"output")), &output) != nil {
		return
	}
	requestCount := 0
	names := []string{}
	seen := make(map[string]struct{})
	for i, raw := range output.Calls {
		var call toolCall
		if json.Unmarshal(raw, &call) != nil {
			continue
		}
		name, args := call.Name, call.Args
		if strings.TrimSpace(name) == "" {
			name = call.Function.Name
			args = call.Function.Arguments
		}
		if strings.TrimSpace(name) == "" {
			continue
		}
		requestCount++
		if _, ok := seen[name]; !ok {
			seen[name] = struct{}{}
			names = append(names, name)
		}
		hash := digest("langfuse-tool-request-v1", parent.TraceID().String(), parent.SpanID().String(), strconv.Itoa(i), call.ID)
		id := pcommon.SpanID(hash[:8])
		key := spanIdentity{parent.TraceID(), id}
		if _, found := existing[key]; found {
			continue
		}
		existing[key] = struct{}{}
		child := spans.AppendEmpty()
		child.SetTraceID(parent.TraceID())
		child.SetSpanID(id)
		child.SetParentSpanID(parent.SpanID())
		child.SetName("\u5de5\u5177\u8bf7\u6c42 \u00b7 " + name)
		child.SetKind(ptrace.SpanKindInternal)
		child.SetStartTimestamp(parent.EndTimestamp())
		child.SetEndTimestamp(parent.EndTimestamp())
		attrs := child.Attributes()
		attrs.PutStr(observation+"type", "event")
		if len(args) > 0 {
			var encoded string
			if json.Unmarshal(args, &encoded) == nil && json.Valid([]byte(encoded)) {
				args = json.RawMessage(encoded)
			}
			attrs.PutStr(observation+"input", string(args))
		}
		attrs.PutStr(metadata+"source", "generation_output")
		attrs.PutStr(metadata+"tool_request_status", "requested")
		attrs.PutStr(metadata+"tool_name", name)
		if call.ID != "" {
			attrs.PutStr(metadata+"tool_call_id", call.ID)
		}
		source.projectV1(child, parent, "tool_request")
	}
	if requestCount == 0 {
		return
	}
	encodedNames, _ := json.Marshal(names)
	parentAttrs.PutStr(metadata+"tool_request_names", string(encodedNames))
	parentAttrs.PutInt(metadata+"tool_request_count", int64(requestCount))
	parentAttrs.PutBool(metadata+"tool_call_requested", true)
	parentAttrs.PutStr(metadata+"tool_request_status", "requested")
	if parent.Status().Code() == ptrace.StatusCodeUnset &&
		attribute(parentAttrs, observation+"level") != "ERROR" &&
		attribute(parentAttrs, metadata+"model_status") == "unknown" {
		parentAttrs.PutStr(metadata+"model_status", "success")
		parentAttrs.PutStr(metadata+"status_source", "inferred_from_response")
	}
}
