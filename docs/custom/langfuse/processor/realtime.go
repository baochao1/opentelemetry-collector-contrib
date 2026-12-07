package langfuseprocessor

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

const realtimeRetention = 30 * time.Minute
const maxRealtimeRuns = 1024

/*
 * realtimeClockSkew bounds how far a span timestamp may sit ahead of wall clock
 * before it is rejected. Production incident: agents that mis-derived
 * startTimeUnixNano sent run boundaries shifted by whole hours (+8h, +16h...).
 * Such a value seeded the envelope, stayed pinned for every later batch, and
 * made the root span carry a timestamp days ahead of its own events, which
 * ReplacingMergeTree could never collapse.
 */
const realtimeClockSkew = time.Hour

type realtimeTraceIO struct {
	mu        sync.Mutex
	runs      map[pcommon.TraceID]runBounds
	nextSweep time.Time
}

type runBounds struct {
	first, last       pcommon.Timestamp
	sealed            bool
	inputAt, outputAt pcommon.Timestamp
	firstID, lastID   string
	input, output     string
	seen              time.Time
	/*
	 * rejected counts spans dropped from this batch for carrying an implausible
	 * timestamp. They must not contribute to the envelope, otherwise one shifted
	 * span drags the root into the future for the lifetime of the run.
	 */
	rejected int
}

func populateRealtimeFallback(attrs pcommon.Map) {
	for _, field := range []string{"input", "output"} {
		key := "langfuse.trace." + field
		if value := attribute(attrs, key); value == "" || value == "null" {
			if value := attribute(attrs, observation+field); value != "" {
				value = realtimeTracePreview(field, value)
				attrs.PutStr(key, value)
			}
		}
	}
}

func (r *realtimeTraceIO) project(td ptrace.Traces) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if r.runs == nil {
		r.runs = make(map[pcommon.TraceID]runBounds)
	}
	if !now.Before(r.nextSweep) {
		for id, b := range r.runs {
			if now.Sub(b.seen) >= realtimeRetention {
				delete(r.runs, id)
			}
		}
		r.nextSweep = now.Add(time.Minute)
	}
	roots := make(map[pcommon.TraceID]ptrace.Span)
	for i := 0; i < td.ResourceSpans().Len(); i++ {
		scopes := td.ResourceSpans().At(i).ScopeSpans()
		for j := 0; j < scopes.Len(); j++ {
			scopes.At(j).Spans().RemoveIf(func(span ptrace.Span) bool {
				id := span.TraceID()
				if !span.ParentSpanID().IsEmpty() || span.SpanID() != realtimeRootID(id) {
					return false
				}
				b := r.runs[id]
				if b.sealed {
					b.seen = now
					r.runs[id] = b
					return true
				}
				if len(r.runs) < maxRealtimeRuns {
					b.first, b.last = span.StartTimestamp(), span.EndTimestamp()
					b.sealed, b.seen = true, now
					r.runs[id] = b
					roots[id] = span
				}
				return false
			})
		}
	}
	for i := 0; i < td.ResourceSpans().Len(); i++ {
		scopes := td.ResourceSpans().At(i).ScopeSpans()
		for j := 0; j < scopes.Len(); j++ {
			spans := scopes.At(j).Spans()
			count := spans.Len()
			for k := 0; k < count; k++ {
				span := spans.At(k)
				attrs := span.Attributes()
				if !span.ParentSpanID().IsEmpty() || attribute(attrs, observation+"type") != "generation" || attribute(attrs, metadata+"original_otel_span_id") == "" {
					continue
				}
				id := span.TraceID()
				b, ok := r.runs[id]
				if !ok && len(r.runs) >= maxRealtimeRuns {
					continue
				}
				original := attribute(attrs, metadata+"original_otel_trace_id") + attribute(attrs, metadata+"original_otel_span_id")
				start, end := span.StartTimestamp(), span.EndTimestamp()
				/*
				 * Drop spans whose envelope sits more than realtimeClockSkew
				 * ahead of wall clock. They stay linked to the root so the trace
				 * structure is intact, but they must not widen the run envelope:
				 * one shifted span used to seed inputAt/outputAt and pin the root
				 * days ahead of the events it contains.
				 */
				if !plausibleTimestamp(start, now) || !plausibleTimestamp(end, now) {
					b.rejected++
				} else {
					if b.firstID == "" || start < b.inputAt || (start == b.inputAt && original < b.firstID) {
						b.inputAt, b.firstID, b.input = start, original, attribute(attrs, observation+"input")
					}
					if b.lastID == "" || end > b.outputAt || (end == b.outputAt && original > b.lastID) {
						b.outputAt, b.lastID, b.output = end, original, attribute(attrs, observation+"output")
					}
				}
				if !b.sealed {
					// Only adopt an envelope built from trustworthy spans. firstID is
					// empty when every span in the batch was rejected, and adopting
					// that would stamp the root at the zero time.
					if b.firstID != "" && b.lastID != "" {
						b.first, b.last = b.inputAt, b.outputAt
					}
				}
				b.seen = now
				r.runs[id] = b
				root, exists := roots[id]
				if !exists && !b.sealed && b.firstID != "" {
					root = spans.AppendEmpty()
					roots[id] = root
					root.SetTraceID(id)
					root.SetSpanID(realtimeRootID(id))
					root.SetKind(ptrace.SpanKindInternal)
					root.SetName(attribute(attrs, "langfuse.trace.name"))
					root.Attributes().PutStr(observation+"type", "agent")
					for _, key := range []string{"langfuse.trace.name", "langfuse.user.id", "langfuse.session.id", "langfuse.trace.metadata.agent_id", metadata + "run_id", metadata + "workspace_id"} {
						if value := attribute(attrs, key); value != "" {
							root.Attributes().PutStr(key, value)
						}
					}
					exists = true
				}
				span.SetParentSpanID(realtimeRootID(id))
				for _, key := range []string{"langfuse.trace.name", "langfuse.trace.input", "langfuse.trace.output"} {
					attrs.Remove(key)
				}
				if !exists {
					continue
				}
				root.SetStartTimestamp(b.first)
				root.SetEndTimestamp(b.last)
				for field, value := range map[string]string{"input": b.input, "output": b.output} {
					if value == "" {
						value = "null"
					}
					preview := realtimeTracePreview(field, value)
					root.Attributes().PutStr("langfuse.trace."+field, preview)
					root.Attributes().PutStr(observation+field, value)
				}
			}
		}
	}
	for id := range roots {
		b := r.runs[id]
		b.sealed = true
		r.runs[id] = b
	}
}

/*
 * plausibleTimestamp reports whether ts can be trusted as an event time.
 * A zero value means the sender did not supply one, which is not corruption.
 * Anything beyond realtimeClockSkew in the future is treated as upstream
 * corruption rather than latency.
 */
func plausibleTimestamp(ts pcommon.Timestamp, now time.Time) bool {
	if ts == 0 {
		return true
	}
	return !time.Unix(0, int64(ts)).After(now.Add(realtimeClockSkew))
}

func realtimeOutputPreview(raw string) string {
	var message struct {
		Content   json.RawMessage
		ToolCalls []toolCall `json:"tool_calls"`
	}
	if json.Unmarshal([]byte(raw), &message) != nil || len(message.ToolCalls) == 0 {
		return raw
	}
	var content string
	if json.Unmarshal(message.Content, &content) == nil && strings.TrimSpace(content) != "" {
		return content
	}
	names := make([]string, 0, len(message.ToolCalls))
	for _, call := range message.ToolCalls {
		name := call.Name
		if name == "" {
			name = call.Function.Name
		}
		if name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return "Tool calls"
	}
	return "Tool calls: " + strings.Join(names, ", ")
}

func realtimeTracePreview(field, raw string) string {
	if field == "output" {
		return realtimeOutputPreview(raw)
	}
	return traceInputPreview(raw)
}

func traceInputPreview(raw string) string {
	if !strings.HasPrefix(strings.TrimSpace(raw), "[") {
		return raw
	}
	var messages []json.RawMessage
	if json.Unmarshal([]byte(raw), &messages) != nil {
		return raw
	}
	for i := len(messages) - 1; i >= 0; i-- {
		var message struct {
			Role    string
			Content json.RawMessage
		}
		if json.Unmarshal(messages[i], &message) != nil || message.Role != "user" {
			continue
		}
		var content any
		if json.Unmarshal(message.Content, &content) != nil {
			continue
		}
		switch value := content.(type) {
		case string:
			if strings.TrimSpace(value) != "" {
				return string(message.Content)
			}
		case []any:
			if len(value) != 0 {
				return string(message.Content)
			}
		case map[string]any:
			if len(value) != 0 {
				return string(message.Content)
			}
		}
	}
	return "null"
}
