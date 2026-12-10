package langfuseprocessor

import (
	"encoding/json"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

func fixture(trace byte, run string) ptrace.Traces {
	td := ptrace.NewTraces()
	spans := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans()
	span := spans.AppendEmpty()
	span.SetTraceID(pcommon.TraceID{trace})
	span.SetSpanID(pcommon.SpanID{1})
	span.SetEndTimestamp(100)
	span.Attributes().PutStr("langfuse.observation.type", "generation")
	span.Attributes().PutStr("service.run", run)
	span.Attributes().PutStr("service.tenant", "tenant")
	span.Attributes().PutStr("langfuse.observation.input", `[{"role":"tool","tool_call_id":"historical"}]`)
	span.Attributes().PutStr("langfuse.observation.output", `{"tool_calls":[{"name":"lookup","id":"a","args":{"key":42}},{"id":"b","function":{"name":"lookup","arguments":"{\"key\":43}"}}]}`)
	return td
}

func TestNormalizeGenerationTraceFields(t *testing.T) {
	td := fixture(1, "run")
	span := td.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
	attrs := span.Attributes()
	attrs.PutStr(metadata+"agent_name", "Lookup")
	attrs.PutStr("langfuse.trace.output", `"final answer"`)
	modelInput := attribute(attrs, observation+"input")

	cfg := Config{}
	cfg.normalize(td)

	for key, want := range map[string]string{
		"langfuse.trace.name":   "Agent · Lookup",
		"langfuse.trace.input":  "null",
		"langfuse.trace.output": `"final answer"`,
		observation + "input":   modelInput,
	} {
		if got := attribute(attrs, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestNormalize(t *testing.T) {
	cfg := Config{Grouping: Grouping{Mode: "standalone_generations", Namespace: "platform", RunAttribute: "service.run", TenantAttribute: "service.tenant"}}
	first, second, missing, other := fixture(1, "run"), fixture(2, "run"), fixture(3, ""), fixture(4, "other")
	for _, td := range []ptrace.Traces{first, second, missing, other} {
		cfg.normalize(td)
		cfg.normalize(td)
		if td.SpanCount() != 3 {
			t.Fatalf("expected one generation and two tool spans, got %d", td.SpanCount())
		}
		spans := td.ResourceSpans().At(0).ScopeSpans().At(0).Spans()
		parent := spans.At(0)
		if count, _ := parent.Attributes().Get(metadata + "tool_request_count"); count.Int() != 2 {
			t.Fatal("expected two tool requests")
		}
		if attribute(parent.Attributes(), metadata+"tool_request_names") != `["lookup"]` {
			t.Fatal("expected a single distinct tool name across both formats")
		}
		if _, exists := parent.Attributes().Get(metadata + "tool_requests"); exists {
			t.Fatal("duplicated tool payload on generation")
		}
		for i := 1; i < 3; i++ {
			child := spans.At(i)
			if child.TraceID() != parent.TraceID() || child.ParentSpanID() != parent.SpanID() || child.StartTimestamp() != 100 || child.EndTimestamp() != 100 {
				t.Fatal("incorrect tool span relationship or timing")
			}
			if v, _ := child.Attributes().Get("langfuse.observation.type"); v.Str() != "tool" {
				t.Fatal("expected tool")
			}
		}
	}
	get := func(td ptrace.Traces) ptrace.Span { return td.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0) }
	if get(first).TraceID() != get(second).TraceID() || get(first).SpanID() == get(second).SpanID() {
		t.Fatal("runs did not merge safely")
	}
	if get(missing).TraceID() != (pcommon.TraceID{3}) || get(other).TraceID() == get(first).TraceID() {
		t.Fatal("unrelated trace merged")
	}
}

func TestGroupingKeepsNativeRelationshipsAndTenantIsolation(t *testing.T) {
	cfg := Config{Grouping: Grouping{Mode: "standalone_generations", Namespace: "platform", RunAttribute: "service.run", TenantAttribute: "service.tenant"}}
	first, second, native := fixture(1, "run"), fixture(2, "run"), fixture(3, "run")
	get := func(td ptrace.Traces) ptrace.Span { return td.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0) }
	get(second).Attributes().PutStr("service.tenant", "other")
	get(native).SetParentSpanID(pcommon.SpanID{2})
	for _, td := range []ptrace.Traces{first, second, native} {
		cfg.normalize(td)
	}
	if get(first).TraceID() == get(second).TraceID() {
		t.Fatal("different tenants grouped together")
	}
	if get(native).TraceID() != (pcommon.TraceID{3}) || get(native).ParentSpanID() != (pcommon.SpanID{2}) {
		t.Fatal("native parent relationship changed")
	}
}

func TestDefaultKeepsNativeTraceAcrossBatches(t *testing.T) {
	if err := (&Config{Grouping: Grouping{Namespace: "platform", RunAttribute: "service.run", TenantAttribute: "service.tenant"}}).Validate(); err == nil {
		t.Fatal("grouping must declare standalone generation mode")
	}
	for _, order := range [][]int{{0, 1}, {1, 0}, {0}} {
		batches := []ptrace.Traces{fixture(1, "run"), fixture(1, "run")}
		first := batches[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans()
		child := batches[1].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
		child.SetSpanID(pcommon.SpanID{2})
		child.SetParentSpanID(pcommon.SpanID{1})
		if len(order) == 1 {
			child.CopyTo(first.AppendEmpty())
		}
		cfg := Config{}
		for _, i := range order {
			cfg.normalize(batches[i])
		}
		if len(order) == 1 {
			child = first.At(1)
		}
		if child.TraceID() != first.At(0).TraceID() || child.ParentSpanID() != first.At(0).SpanID() || first.At(0).TraceID() != (pcommon.TraceID{1}) {
			t.Fatal("native relationship changed")
		}
	}
}

func TestSourceProfileProjectsConfiguredIdentity(t *testing.T) {
	traces := fixture(1, "run")
	spans := traces.ResourceSpans().At(0).ScopeSpans().At(0).Spans()
	spans.At(0).Attributes().PutStr("custom.workspace", "local-workspace")
	cfg := Config{Source: SourceConfig{
		Platform: "test_agent", Namespace: "desktop",
		Attributes: map[string]string{"workspace.id": "custom.workspace"},
	}}
	cfg.normalize(traces)
	for i := 0; i < spans.Len(); i++ {
		var fields struct {
			Source    struct{ Platform, Namespace string }
			Workspace struct{ ID string }
		}
		err := json.Unmarshal([]byte(attribute(spans.At(i).Attributes(), metadata+"v1")), &fields)
		if err != nil || fields.Source.Platform != "test_agent" || fields.Source.Namespace != "desktop" || fields.Workspace.ID != "local-workspace" {
			t.Fatalf("incorrect profile projection at span %d: %+v, %v", i, fields, err)
		}
	}
}

func TestStandaloneTraceIO(t *testing.T) {
	span := ptrace.NewTraces().ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	attrs := span.Attributes()
	input := `[{"role":"system","content":"system instructions"},{"role":"user","content":"title request"}]`
	output := `{"role":"assistant","content":"short title"}`
	attrs.PutStr(observation+"input", input)
	attrs.PutStr(observation+"output", output)
	setGenerationTraceFields(span, true)
	if attribute(attrs, "langfuse.trace.input") != `"title request"` || attribute(attrs, "langfuse.trace.output") != output ||
		attribute(attrs, observation+"input") != input {
		t.Fatal("standalone IO did not preserve the user request and original generation input")
	}
	attrs.Remove("langfuse.trace.input")
	attrs.Remove("langfuse.trace.output")
	attrs.PutStr(metadata+"run_id", "agent-run")
	setGenerationTraceFields(span, true)
	if attribute(attrs, "langfuse.trace.input") != "null" || attribute(attrs, "langfuse.trace.output") != "null" {
		t.Fatal("a run-scoped generation must not provide trace-level IO")
	}
}

func TestRealtimeTraceIOAcrossRequests(t *testing.T) {
	state := realtimeTraceIO{}
	grouping := Grouping{Mode: "standalone_generations", Namespace: "test", RunAttribute: "service.run", TenantAttribute: "service.tenant"}
	var rootID pcommon.SpanID
	rootCount := 0
	for i := byte(1); i <= 3; i++ {
		td := fixture(i, "same")
		spans := td.ResourceSpans().At(0).ScopeSpans().At(0).Spans()
		span := spans.At(0)
		span.SetStartTimestamp(pcommon.Timestamp(4 - i))
		span.SetEndTimestamp(pcommon.Timestamp(i + 10))
		span.Attributes().PutStr(observation+"input", string(rune('A'+i)))
		span.Attributes().PutStr(observation+"output", string(rune('a'+i)))
		grouping.apply(span)
		state.project(td)
		for j := 0; j < spans.Len(); j++ {
			root := spans.At(j)
			if !root.ParentSpanID().IsEmpty() {
				continue
			}
			rootCount++
			rootID = root.SpanID()
			if root.StartTimestamp() != 3 || root.EndTimestamp() != 11 {
				t.Fatalf("batch %d changed root bounds", i)
			}
		}
		if rootID.IsEmpty() || span.ParentSpanID() != rootID {
			t.Fatal("generation has wrong root")
		}
		bounds := state.runs[span.TraceID()]
		if bounds.first != 3 || bounds.last != 11 {
			t.Fatalf("batch %d changed stored root bounds", i)
		}
		if bounds.input != string(rune('A'+i)) || bounds.output != string(rune('a'+i)) {
			t.Fatalf("batch %d did not update input/output", i)
		}
	}
	if rootCount != 1 {
		t.Fatalf("want one root across batches, got %d", rootCount)
	}
}

func TestRealtimeTraceToolOnlyOutput(t *testing.T) {
	td := fixture(1, "same")
	spans := td.ResourceSpans().At(0).ScopeSpans().At(0).Spans()
	generation := spans.At(0)
	raw := attribute(generation.Attributes(), observation+"output")
	grouping := Grouping{Mode: "standalone_generations", Namespace: "test", RunAttribute: "service.run", TenantAttribute: "service.tenant"}
	grouping.apply(generation)
	state := realtimeTraceIO{}
	state.project(td)
	if got := attribute(spans.At(1).Attributes(), "langfuse.trace.output"); got != "Tool calls: lookup, lookup" {
		t.Fatalf("trace output: %q", got)
	}
	if got := attribute(generation.Attributes(), observation+"output"); got != raw {
		t.Fatalf("generation output changed: %q", got)
	}
}

func TestRealtimeTraceReusesExistingRoot(t *testing.T) {
	td := fixture(1, "same")
	scopes := td.ResourceSpans().At(0).ScopeSpans()
	generation := scopes.At(0).Spans().At(0)
	grouping := Grouping{Mode: "standalone_generations", Namespace: "test", RunAttribute: "service.run", TenantAttribute: "service.tenant"}
	grouping.apply(generation)
	rootID := realtimeRootID(generation.TraceID())
	for i := 0; i < 2; i++ {
		root := scopes.AppendEmpty().Spans().AppendEmpty()
		root.SetTraceID(generation.TraceID())
		root.SetSpanID(rootID)
		root.SetStartTimestamp(10)
		root.SetEndTimestamp(20)
		root.SetName("existing agent")
	}
	state := realtimeTraceIO{}
	state.project(td)
	if td.SpanCount() != 2 || generation.ParentSpanID() != rootID {
		t.Fatal("expected one reused root and its generation")
	}
	root := scopes.At(1).Spans().At(0)
	if root.Name() != "existing agent" || root.StartTimestamp() != 10 || root.EndTimestamp() != 20 {
		t.Fatal("existing root was not preserved")
	}
}

func TestRealtimeTraceInputExcludesModelHistory(t *testing.T) {
	td := fixture(1, "same")
	spans := td.ResourceSpans().At(0).ScopeSpans().At(0).Spans()
	generation := spans.At(0)
	raw := `[{"role":"system","content":"instructions"},{"role":"user","content":"old"},{"role":"tool","content":"tool data"},{"role":"user","content":"current"},{"role":"user","content":" "}]`
	generation.Attributes().PutStr(observation+"input", raw)
	grouping := Grouping{Mode: "standalone_generations", Namespace: "test", RunAttribute: "service.run", TenantAttribute: "service.tenant"}
	grouping.apply(generation)
	state := realtimeTraceIO{}
	state.project(td)
	if got := attribute(spans.At(1).Attributes(), "langfuse.trace.input"); got != `"current"` {
		t.Fatalf("trace input: %q", got)
	}
	if got := attribute(generation.Attributes(), observation+"input"); got != raw {
		t.Fatalf("generation input changed: %q", got)
	}
}

// testClock returns a timestamp offset from wall clock so it survives the
// plausibility window enforced by project().
func testClock(offset time.Duration) pcommon.Timestamp {
	return pcommon.Timestamp(time.Now().Add(offset).UnixNano())
}

/*
 * TestRealtimeRejectsFutureRootBoundary reproduces the production incident
 * where agents mis-derived startTimeUnixNano and shifted it by whole hours. Such
 * a span used to seed the run envelope, pinning the root span days ahead of the
 * events it contains and making the row unmergeable in ClickHouse.
 */
func TestRealtimeRejectsFutureRootBoundary(t *testing.T) {
	state := realtimeTraceIO{}
	grouping := Grouping{Mode: "standalone_generations", Namespace: "test", RunAttribute: "service.run", TenantAttribute: "service.tenant"}
	td := fixture(1, "same")
	spans := td.ResourceSpans().At(0).ScopeSpans().At(0).Spans()
	span := spans.At(0)
	span.SetStartTimestamp(testClock(8 * time.Hour))
	span.SetEndTimestamp(testClock(9 * time.Hour))
	grouping.apply(span)
	state.project(td)
	if spans.Len() != 1 {
		t.Fatalf("a shifted span must not produce a root, got %d spans", spans.Len())
	}
	b := state.runs[span.TraceID()]
	if b.sealed {
		t.Fatal("run must stay unsealed so a later trustworthy batch can seed it")
	}
	if b.rejected != 1 {
		t.Fatalf("rejected = %d, want 1", b.rejected)
	}
}

/*
 * TestRealtimeRootIgnoresShiftedSiblingBatch keeps the good case intact: a
 * plausible batch pins the envelope, and a later shifted copy of the same run
 * must not widen it.
 */
func TestRealtimeRootIgnoresShiftedSiblingBatch(t *testing.T) {
	state := realtimeTraceIO{}
	grouping := Grouping{Mode: "standalone_generations", Namespace: "test", RunAttribute: "service.run", TenantAttribute: "service.tenant"}

	good := fixture(1, "same")
	gs := good.ResourceSpans().At(0).ScopeSpans().At(0).Spans()
	g := gs.At(0)
	start, end := testClock(-3*time.Minute), testClock(-2*time.Minute)
	g.SetStartTimestamp(start)
	g.SetEndTimestamp(end)
	grouping.apply(g)
	state.project(good)
	if gs.Len() != 2 {
		t.Fatalf("want generation and root, got %d", gs.Len())
	}
	root := gs.At(1)
	if root.StartTimestamp() != start || root.EndTimestamp() != end {
		t.Fatalf("root envelope = %d/%d, want %d/%d", root.StartTimestamp(), root.EndTimestamp(), start, end)
	}

	shifted := fixture(2, "same")
	ss := shifted.ResourceSpans().At(0).ScopeSpans().At(0).Spans()
	s := ss.At(0)
	s.SetStartTimestamp(testClock(16 * time.Hour))
	s.SetEndTimestamp(testClock(17 * time.Hour))
	grouping.apply(s)
	state.project(shifted)
	if ss.Len() != 1 {
		t.Fatalf("shifted batch must not re-emit a root, got %d spans", ss.Len())
	}
	b := state.runs[s.TraceID()]
	if b.first != start || b.last != end {
		t.Fatalf("envelope moved to %d/%d, want %d/%d", b.first, b.last, start, end)
	}
}

/*
 * TestRealtimeRootStableAcrossBatches is the merge-safety guarantee: every batch
 * of one run must stamp the root with an identical envelope so
 * ReplacingMergeTree can collapse the re-sends into a single row.
 */
func TestRealtimeRootStableAcrossBatches(t *testing.T) {
	state := realtimeTraceIO{}
	grouping := Grouping{Mode: "standalone_generations", Namespace: "test", RunAttribute: "service.run", TenantAttribute: "service.tenant"}
	var first, last pcommon.Timestamp
	for i := byte(1); i <= 4; i++ {
		td := fixture(i, "same")
		spans := td.ResourceSpans().At(0).ScopeSpans().At(0).Spans()
		span := spans.At(0)
		span.SetStartTimestamp(testClock(time.Duration(i) * time.Second))
		span.SetEndTimestamp(testClock(time.Duration(i)*time.Second + 5*time.Second))
		grouping.apply(span)
		state.project(td)
		/*
		 * The root is emitted once, by the batch that opens the run. Later batches
		 * only point their generation at the same root ID, which is what keeps the
		 * write-back timestamp stable.
		 */
		if i == 1 {
			if spans.Len() != 2 {
				t.Fatalf("first batch must emit a root, got %d spans", spans.Len())
			}
			root := spans.At(1)
			first, last = root.StartTimestamp(), root.EndTimestamp()
		} else if spans.Len() != 1 {
			t.Fatalf("batch %d must not re-emit a root, got %d spans", i, spans.Len())
		}
		if spans.At(0).ParentSpanID() != realtimeRootID(spans.At(0).TraceID()) {
			t.Fatalf("batch %d generation points at the wrong root", i)
		}
		b := state.runs[spans.At(0).TraceID()]
		if b.first != first || b.last != last {
			t.Fatalf("batch %d moved the envelope: %d/%d, want %d/%d",
				i, b.first, b.last, first, last)
		}
	}
}
