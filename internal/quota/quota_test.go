package quota

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/portal"
)

func TestAccountAndSelectedKeyBuckets(t *testing.T) {
	var summary portal.Summary
	if err := json.Unmarshal([]byte(`{
		"found":true,"quota-scopes":[{"scope":"account",
		"quota-limits":{"cost":{"day":10},"requests":{"5h":100},"tokens":{"week":1000}},
		"quota-usage":{"total":{"cost":{"day":9},"requests":{"5h":80},"tokens":{"week":900}},
			"five-hour-resets-at":"2030-01-01T01:00:00Z"},
		"period-spending":[{"period":"day","limit":10,"used":9,"resets_at":"2030-01-02T00:00:00Z"}]}]
	}`), &summary); err != nil {
		t.Fatal(err)
	}
	var key portal.Key
	if err := json.Unmarshal([]byte(`{"id":"key-a","quota-limits":{"requests":{"day":50}},
		"quota-usage":{"total":{"requests":{"day":46}},"rules":[{"id":"rule","used":{"tokens":{"day":91}}}]},
		"model-rules":[{"id":"rule","limits":{"tokens":{"day":100}}}]}`), &key); err != nil {
		t.Fatal(err)
	}
	b := Buckets(summary, portal.Account{}, &key)
	if len(b) != 5 {
		t.Fatalf("expected five distinct buckets: %+v", b)
	}
	if b[0].Metric != "cost" || b[0].ResetsAt == nil || b[1].ResetsAt == nil || b[4].RuleID != "rule" {
		t.Fatalf("scope, rule, or reset data missing: %+v", b)
	}
}

func TestThresholdDeduplicationAfterRestart(t *testing.T) {
	var state State
	snap := Snapshot{At: time.Now(), Buckets: []Bucket{
		{Scope: "account", Metric: "cost", Window: "day", RemainingPercent: 14},
		{Scope: "key", KeyID: "key-a", Metric: "requests", Window: "day", RemainingPercent: 15},
	}}
	if alerts := state.Observe(snap, 15); len(alerts) != 1 {
		t.Fatalf("first alerts: %v", alerts)
	}
	data, _ := json.Marshal(state)
	state = State{}
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	if alerts := state.Observe(snap, 15); len(alerts) != 0 {
		t.Fatalf("duplicate alerts: %v", alerts)
	}
	snap.Buckets = append([]Bucket(nil), snap.Buckets...)
	snap.Buckets[0].RemainingPercent = 20
	snap.Buckets[1].RemainingPercent = 14
	if alerts := state.Observe(snap, 15); len(alerts) != 1 || alerts[0].Bucket.Scope != "key" {
		t.Fatalf("key crossing: %v", alerts)
	}
	snap.Buckets = append([]Bucket(nil), snap.Buckets...)
	snap.Buckets[0].RemainingPercent = 5
	if alerts := state.Observe(snap, 15); len(alerts) != 1 || alerts[0].Bucket.Scope != "account" {
		t.Fatalf("account crossing: %v", alerts)
	}
}
