package pipeline

import "testing"

func TestUsageTotalsAndGroups(t *testing.T) {
	t.Parallel()
	runs := UsageRuns(sampleUsageEvents())
	tot := TotalUsage(runs)
	if tot.Runs != 3 || tot.USD != 4 || tot.Estimated != 2 || tot.ReworkUSD != 2 || tot.Unknown != 2 || tot.Missing != 1 {
		t.Fatalf("totals = %+v", tot)
	}
	for by, count := range map[string]int{"repo": 2, "stage": 3, "bead": 2, "day": 1, "model": 4} {
		t.Run(by, func(t *testing.T) {
			rows := GroupUsage(runs, by)
			var sum UsageTotals
			for _, row := range rows {
				sum.Add(row.UsageTotals)
			}
			if len(rows) != count || sum.Tokens() != 1000003 || sum.USD != 4 {
				t.Errorf("%+v", rows)
			}
		})
	}
}
