package quota

import (
	"math"
	"sort"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/portal"
)

type Bucket struct {
	Scope            string     `json:"scope"`
	KeyID            string     `json:"key_id,omitempty"`
	RuleID           string     `json:"rule_id,omitempty"`
	Metric           string     `json:"metric"`
	Window           string     `json:"window"`
	Limit            float64    `json:"limit"`
	Used             float64    `json:"used"`
	RemainingPercent float64    `json:"remaining_percent"`
	ResetsAt         *time.Time `json:"resets_at,omitempty"`
}

func add(dst *[]Bucket, id Bucket, limit, used float64) {
	if limit <= 0 || used < 0 || math.IsNaN(limit) || math.IsNaN(used) ||
		math.IsInf(limit, 0) || math.IsInf(used, 0) {
		return
	}
	id.Limit, id.Used = limit, used
	id.RemainingPercent = 100 * math.Max(0, (limit-used)/limit)
	*dst = append(*dst, id)
}

func matrix(dst *[]Bucket, id Bucket, limits, used portal.Matrix) {
	for _, metric := range []struct {
		name         string
		limits, used portal.Windows
	}{
		{"cost", limits.Cost, used.Cost}, {"requests", limits.Requests, used.Requests},
		{"tokens", limits.Tokens, used.Tokens},
	} {
		id.Metric = metric.name
		l, u := metric.limits, metric.used
		for _, window := range []struct {
			name        string
			limit, used float64
		}{
			{"5h", l.FiveHour, u.FiveHour}, {"day", l.Day, u.Day}, {"week", l.Week, u.Week},
			{"month", l.Month, u.Month}, {"lifetime", l.Lifetime, u.Lifetime},
		} {
			cell := id
			cell.Window = window.name
			if cell.Window != "5h" {
				cell.ResetsAt = nil
			}
			add(dst, cell, window.limit, window.used)
		}
	}
}

func totals(dst *[]Bucket, id Bucket, limits *portal.Matrix, usage *portal.Usage, periods []portal.Period) {
	start := len(*dst)
	if limits != nil && usage != nil && usage.Total != nil {
		id.ResetsAt = usage.FiveHourResetsAt
		matrix(dst, id, *limits, *usage.Total)
	}
	for _, period := range periods {
		existing := false
		for i := start; i < len(*dst); i++ {
			b := &(*dst)[i]
			if b.Metric == "cost" && b.Window == period.Window {
				if period.Reset != nil {
					b.ResetsAt = period.Reset
				}
				existing = true
				break
			}
		}
		if !existing {
			cell := id
			cell.Metric, cell.Window, cell.ResetsAt = "cost", period.Window, period.Reset
			add(dst, cell, period.Limit, period.Used)
		}
	}
}

func rules(dst *[]Bucket, id Bucket, limits []portal.Rule, usage *portal.Usage) {
	if usage == nil {
		return
	}
	id.ResetsAt = usage.FiveHourResetsAt
	byID := make(map[string]portal.Matrix, len(usage.Rules))
	for _, rule := range usage.Rules {
		byID[rule.ID] = rule.Used
	}
	for _, rule := range limits {
		if used, ok := byID[rule.ID]; ok && rule.ID != "" {
			id.RuleID = rule.ID
			matrix(dst, id, rule.Limits, used)
		}
	}
}

func Buckets(summary portal.Summary, account portal.Account, selected *portal.Key) []Bucket {
	out := make([]Bucket, 0)
	accountID := Bucket{Scope: "account"}
	for _, scope := range summary.Scopes {
		if scope.Scope == "account" {
			totals(&out, accountID, scope.Limits, scope.Usage, scope.Periods)
			break
		}
	}
	if l := summary.Legacy; l != nil {
		for _, cell := range []struct {
			metric, window string
			limit, used    *float64
		}{
			{"requests", "day", l.DailyLimit, l.DailyUsed}, {"requests", "lifetime", l.TotalLimit, l.TotalUsed},
			{"cost", "day", l.DailyCost, l.DailyCostUsed}, {"cost", "lifetime", l.TotalCost, l.TotalCostUsed},
		} {
			if cell.limit == nil || cell.used == nil {
				continue
			}
			existing := false
			for _, bucket := range out {
				if bucket.Metric == cell.metric && bucket.Window == cell.window {
					existing = true
					break
				}
			}
			if !existing {
				id := accountID
				id.Metric, id.Window = cell.metric, cell.window
				add(&out, id, *cell.limit, *cell.used)
			}
		}
	}
	rules(&out, accountID, account.Rules, account.Usage)
	if selected != nil {
		id := Bucket{Scope: "key", KeyID: selected.ID}
		totals(&out, id, selected.Limits, selected.Usage, selected.Periods)
		rules(&out, id, selected.Rules, selected.Usage)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].identity() < out[j].identity() })
	return out
}

func (b Bucket) identity() string {
	return b.Scope + "/" + b.KeyID + "/" + b.RuleID + "/" + b.Metric + "/" + b.Window
}

type Snapshot struct {
	At             time.Time `json:"observed_at"`
	Buckets        []Bucket  `json:"buckets"`
	KeyUnavailable bool      `json:"key_unavailable,omitempty"`
}

type Event struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	Bucket *Bucket   `json:"bucket,omitempty"`
}

type State struct {
	Snapshot *Snapshot       `json:"snapshot"`
	Below    map[string]bool `json:"below,omitempty"`
	Events   []Event         `json:"events,omitempty"`
}

func (s *State) Record(event Event) {
	s.Events = append(s.Events, event)
	if len(s.Events) > 200 {
		s.Events = append([]Event(nil), s.Events[len(s.Events)-200:]...)
	}
}

func (s *State) Observe(snapshot Snapshot, threshold float64) []Event {
	next := make(map[string]bool)
	var crossings []Event
	for _, b := range snapshot.Buckets {
		if b.RemainingPercent >= threshold {
			continue
		}
		id := b.identity()
		next[id] = true
		if !s.Below[id] {
			event := Event{At: snapshot.At, Kind: "quota_low", Bucket: &b}
			crossings = append(crossings, event)
			s.Record(event)
		}
	}
	s.Snapshot, s.Below = &snapshot, next
	return crossings
}
