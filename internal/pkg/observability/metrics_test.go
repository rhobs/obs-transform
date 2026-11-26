package observability

import (
	"sync"
	"testing"
	"time"
)

func TestApplicationMetrics(t *testing.T) {
	metrics := NewMetrics()
	ctx := WithRequest(t.Context(), metrics, "prod-west")
	var workers sync.WaitGroup
	for range 20 {
		workers.Go(func() { ObservePolicy(ctx, "tenant-scope", "applied", time.Millisecond) })
	}
	workers.Wait()
	ObservePolicy(ctx, "tenant-scope", "not_matched", 2*time.Millisecond)
	ObservePolicy(ctx, "environment", "evaluation_error", time.Millisecond)
	ObserveLookup(ctx, "owned", 10*time.Millisecond)
	ObserveLookup(ctx, "foreign", 20*time.Millisecond)
	families, err := metrics.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	for _, family := range families {
		name := family.GetName()
		seen[name] = true
		switch name {
		case "ext_proc_policy_evaluations_total":
			if len(family.Metric) != 3 {
				t.Fatalf("policy outcomes = %d, want 3", len(family.Metric))
			}
			for _, metric := range family.Metric {
				labels := map[string]string{}
				for _, label := range metric.Label {
					labels[label.GetName()] = label.GetValue()
				}
				if labels["tenant"] != "prod-west" || len(labels) != 3 {
					t.Fatal("unexpected policy labels")
				}
				if labels["outcome"] == "applied" && metric.GetCounter().GetValue() != 20 {
					t.Fatal("lost concurrent policy observations")
				}
			}
		case "ext_proc_policy_duration_seconds":
			if len(family.Metric) != 2 {
				t.Fatal("policy duration must have one series per configured policy")
			}
			for _, metric := range family.Metric {
				for _, label := range metric.Label {
					if label.GetName() == "policy" && label.GetValue() == "tenant-scope" {
						if metric.GetHistogram().GetSampleCount() != 21 {
							t.Fatal("policy duration omitted an outcome")
						}
					}
				}
			}
		case "ext_proc_alertmanager_lookup_duration_seconds":
			if len(family.Metric) != 2 {
				t.Fatal("lookup outcomes were not distinguished")
			}
			for _, metric := range family.Metric {
				if len(metric.Label) != 1 || metric.Label[0].GetName() != "outcome" || metric.GetHistogram().GetSampleCount() != 1 {
					t.Fatal("unexpected lookup labels or count")
				}
			}
		}
	}
	for _, name := range []string{"ext_proc_policy_evaluations_total", "ext_proc_policy_duration_seconds", "ext_proc_alertmanager_lookup_duration_seconds", "go_goroutines"} {
		if !seen[name] {
			t.Errorf("missing %s", name)
		}
	}
	for _, name := range []string{"ext_proc_streams_total", "ext_proc_messages_total", "ext_proc_processing_duration_seconds", "ext_proc_rejections_total"} {
		if seen[name] {
			t.Errorf("metric duplicates Envoy telemetry: %s", name)
		}
	}
}
