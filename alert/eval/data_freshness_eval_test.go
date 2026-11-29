package eval

import (
	"github.com/ccfos/nightingale/v6/models"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestFreshnessExpressionEvaluatesEmptyStaleAndFresh(t *testing.T) {
	for _, tc := range []struct {
		name       string
		count, age float64
		fire       bool
	}{
		{"fresh", 1, 20, false}, {"stale", 1, 1801, true}, {"empty", 0, -1, true}, {"future", 1, -2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := newAnomalyTestWorker()
			s2 := fakeSeries("A", model.Metric{"__name__": "value"}, tc.age)
			setAnomalyTestDatasource(t, worker, &fakeTriggerDatasource{series: map[string][]models.DataResp{"A": {s2}}})
			setAnomalyRuleConfig(t, worker, models.RuleQuery{Queries: []interface{}{map[string]interface{}{"ref": "A"}}, Triggers: []models.Trigger{{Exp: "$A.value < 0 || $A.value > 1800", Severity: 2}}})
			points, _, err := worker.GetAnomalyPoint(worker.Rule, worker.DatasourceId)
			require.NoError(t, err)
			if tc.fire {
				require.NotEmpty(t, points)
			} else {
				require.Empty(t, points)
			}
		})
	}
}
