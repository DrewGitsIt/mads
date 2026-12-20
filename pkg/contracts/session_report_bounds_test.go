package contracts_test

import (
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// Context occupancy is only ever the provider's measured figure. Without
// one the report says unknown, never a sum of the turn's billing fields:
// across a turn's calls that overstates occupancy by roughly its call count.
func TestSessionReportContextIsMeasuredOrUnknown(t *testing.T) {
	tests := []struct {
		name  string
		usage contracts.Usage
		want  contracts.ReportContext
	}{
		{"reported occupancy wins", contracts.Usage{ContextTokens: 500, InputTokens: 1, CacheReadInputTokens: 2, CacheCreationInputTokens: 4}, contracts.ReportContext{Used: 500}},
		{"all three billing fields", contracts.Usage{InputTokens: 1, CacheReadInputTokens: 20, CacheCreationInputTokens: 400}, contracts.ReportContext{Unknown: true}},
		{"cache read only", contracts.Usage{CacheReadInputTokens: 20}, contracts.ReportContext{Unknown: true}},
		{"cache creation only", contracts.Usage{CacheCreationInputTokens: 400}, contracts.ReportContext{Unknown: true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u := tc.usage
			rep := contracts.BuildSessionReport(contracts.Session{ID: "s", LastUsage: &u}, contracts.ReportInputs{Now: reportNow})
			if rep.Context == nil || *rep.Context != tc.want {
				t.Errorf("context = %+v, want %+v", rep.Context, tc.want)
			}
		})
	}
}

// The sections appear exactly when there is something to say: tokens for a
// session with a turn or any counts, limits for a plan with a live window,
// cost for a usage-billed session that has spent something.
func TestSessionReportSectionThresholds(t *testing.T) {
	live := []contracts.RateLimit{{ID: "five_hour", UsedPct: 10, ResetsAt: reportNow.Add(time.Hour)}}
	expired := []contracts.RateLimit{{ID: "five_hour", UsedPct: 10, ResetsAt: reportNow.Add(-time.Hour)}}
	tests := []struct {
		name       string
		sess       contracts.Session
		wantTokens bool
		wantLimits bool
		wantAt     bool
		wantCost   bool
	}{
		{"no totals", contracts.Session{}, false, false, false, false},
		{"totals with nothing in them", contracts.Session{UsageTotals: &contracts.UsageTotals{}}, false, false, false, false},
		{"one turn, no counts", contracts.Session{UsageTotals: &contracts.UsageTotals{Turns: 1}}, true, false, false, false},
		{"counts, no turns", contracts.Session{UsageTotals: &contracts.UsageTotals{TokenCounts: contracts.TokenCounts{Output: 1}}}, true, false, false, false},
		{"plan with a live window", contracts.Session{Billing: &contracts.SessionBilling{
			Mode: contracts.BillingPlan, Limits: live, LimitsAt: reportTime(reportNow)}}, false, true, true, false},
		{"plan with only expired windows", contracts.Session{Billing: &contracts.SessionBilling{
			Mode: contracts.BillingPlan, Limits: expired, LimitsAt: reportTime(reportNow)}}, false, false, false, false},
		{"plan with no windows", contracts.Session{Billing: &contracts.SessionBilling{
			Mode: contracts.BillingPlan, LimitsAt: reportTime(reportNow)}}, false, false, false, false},
		{"usage-billed, nothing spent", contracts.Session{
			Billing:     &contracts.SessionBilling{Mode: contracts.BillingUsage},
			UsageTotals: &contracts.UsageTotals{Turns: 1}}, true, false, false, false},
		{"usage-billed, something spent", contracts.Session{
			Billing:     &contracts.SessionBilling{Mode: contracts.BillingUsage},
			UsageTotals: &contracts.UsageTotals{Turns: 1, CostUSD: 0.01}}, true, false, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rep := contracts.BuildSessionReport(tc.sess, contracts.ReportInputs{Now: reportNow})
			if got := rep.Tokens != nil; got != tc.wantTokens {
				t.Errorf("tokens section present = %v, want %v", got, tc.wantTokens)
			}
			if got := len(rep.Limits) > 0; got != tc.wantLimits {
				t.Errorf("limits present = %v, want %v", got, tc.wantLimits)
			}
			if got := rep.LimitsAt != nil; got != tc.wantAt {
				t.Errorf("limits_at present = %v, want %v", got, tc.wantAt)
			}
			if got := rep.Cost != nil; got != tc.wantCost {
				t.Errorf("cost present = %v, want %v", got, tc.wantCost)
			}
		})
	}
}
