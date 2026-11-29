package tools

import (
	"reflect"
	"strings"
	"testing"
)

func TestFreshnessQuery(t *testing.T) {
	for _, kind := range []string{"mysql", "pgsql"} {
		t.Run(kind, func(t *testing.T) {
			s := freshnessSpec{Type: kind, Database: "crawler", Schema: "public", Table: "news", TimeColumn: "created_at", Mode: "freshness", Threshold: 1800, Interval: 300}
			query, condition, err := s.query()
			if err != nil || !strings.Contains(query, "MAX(") || !strings.Contains(condition, "$A.value < 0") {
				t.Fatalf("query=%q condition=%q err=%v", query, condition, err)
			}
			s.Mode = "count"
			s.WindowSeconds = 3600
			s.Threshold = 5
			query, condition, err = s.query()
			if err != nil || !strings.Contains(query, "COUNT(*)") || condition != "$A.value < 5" {
				t.Fatalf("query=%q condition=%q err=%v", query, condition, err)
			}
			s.Table = "x;DROP"
			if _, _, err = s.query(); err == nil {
				t.Fatal("unsafe identifier accepted")
			}
		})
	}
}

func TestFreshnessScheduleSplitsOvernightAndValidates(t *testing.T) {
	raw := `{"timezone":"Asia/Shanghai","windows":[{"start":"21:00","end":"02:00","days":[1,5]}]}`
	s, err := parseFreshnessSchedule(raw)
	if err != nil {
		t.Fatal(err)
	}
	starts, ends, days := s.ruleWindows()
	if !reflect.DeepEqual(starts, []string{"21:00", "00:00"}) || !reflect.DeepEqual(ends, []string{"24:00", "02:00"}) || !reflect.DeepEqual(days, [][]string{{"1", "5"}, {"2", "6"}}) {
		t.Fatalf("invalid windows: %v %v %v", starts, ends, days)
	}
	for _, invalid := range []string{`{"timezone":"Bad/Zone","windows":[{"start":"09:00","end":"17:00","days":[1]}]}`, `{"windows":[{"start":"9:00","end":"17:00","days":[1]}]}`, `{"windows":[{"start":"09:00","end":"17:00","days":[8]}]}`, `{"windows":[{"start":"09:00","end":"17:00","days":[1,1]}]}`} {
		if _, err := parseFreshnessSchedule(invalid); err == nil {
			t.Fatalf("accepted invalid schedule %s", invalid)
		}
	}
}
