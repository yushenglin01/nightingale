package tools

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// freshnessSpec describes an aggregate that can be executed without arbitrary SQL.
// Identifiers are restricted to the syntax understood by the PostgreSQL datasource's
// database.schema.table rewriter. No user-supplied fragments are interpolated.
type freshnessSpec struct {
	Type          string `json:"type"`
	Database      string `json:"database"`
	Schema        string `json:"schema"`
	Table         string `json:"table"`
	TimeColumn    string `json:"time_column"`
	Mode          string `json:"mode"`
	WindowSeconds int    `json:"window_seconds"`
	Threshold     int    `json:"threshold"`
	Interval      int    `json:"interval"`
}

var freshnessTime = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

const freshnessEmptyValue = -1000000000000

var freshnessIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (s freshnessSpec) query() (string, string, error) {
	if s.Type != "mysql" && s.Type != "pgsql" {
		return "", "", fmt.Errorf("unsupported datasource type")
	}
	for _, v := range []string{s.Database, s.Table, s.TimeColumn} {
		if !freshnessIdentifier.MatchString(v) || len(v) > 63 {
			return "", "", fmt.Errorf("database, table and time column must be simple identifiers")
		}
	}
	if s.Type == "pgsql" && (!freshnessIdentifier.MatchString(s.Schema) || len(s.Schema) > 63) {
		return "", "", fmt.Errorf("schema must be a simple identifier")
	}
	if s.Interval < 30 || s.Interval > 86400 {
		return "", "", fmt.Errorf("interval must be between 30 and 86400 seconds")
	}
	var table, col string
	if s.Type == "mysql" {
		table = "`" + s.Database + "`.`" + s.Table + "`"
		col = "`" + s.TimeColumn + "`"
	} else {
		table = s.Database + "." + s.Schema + "." + s.Table
		col = `"` + s.TimeColumn + `"`
	}
	switch s.Mode {
	case "freshness":
		if s.Threshold < 1 || s.Threshold > 31536000 {
			return "", "", fmt.Errorf("freshness threshold must be 1..31536000 seconds")
		}
		if s.Type == "mysql" {
			return fmt.Sprintf("SELECT COALESCE(TIMESTAMPDIFF(SECOND, MAX(%s), NOW()), -1000000000000) AS value FROM %s", col, table), fmt.Sprintf("$A.value < 0 || $A.value > %d", s.Threshold), nil
		}
		return fmt.Sprintf("SELECT COALESCE(EXTRACT(EPOCH FROM (NOW() - MAX(%s))), -1000000000000) AS value FROM %s", col, table), fmt.Sprintf("$A.value < 0 || $A.value > %d", s.Threshold), nil
	case "count":
		if s.Threshold < 1 || s.Threshold > 1000000000 || s.WindowSeconds < 1 || s.WindowSeconds > 31536000 {
			return "", "", fmt.Errorf("count threshold or window out of range")
		}
		if s.Type == "mysql" {
			return fmt.Sprintf("SELECT COUNT(*) AS value FROM %s WHERE %s >= NOW() - INTERVAL %d SECOND AND %s <= NOW()", table, col, s.WindowSeconds, col), fmt.Sprintf("$A.value < %d", s.Threshold), nil
		}
		return fmt.Sprintf("SELECT COUNT(*) AS value FROM %s WHERE %s >= NOW() - INTERVAL '%d seconds' AND %s <= NOW()", table, col, s.WindowSeconds, col), fmt.Sprintf("$A.value < %d", s.Threshold), nil
	default:
		return "", "", fmt.Errorf("mode must be freshness or count")
	}
}

type freshnessWindow struct {
	Start string `json:"start"`
	End   string `json:"end"`
	Days  []int  `json:"days"`
}
type freshnessSchedule struct {
	Timezone string            `json:"timezone"`
	Windows  []freshnessWindow `json:"windows"`
}

func parseFreshnessSchedule(raw string) (freshnessSchedule, error) {
	if raw == "" {
		return freshnessSchedule{Timezone: "", Windows: []freshnessWindow{{Start: "00:00", End: "00:00", Days: []int{0, 1, 2, 3, 4, 5, 6}}}}, nil
	}
	var s freshnessSchedule
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return s, fmt.Errorf("invalid schedule: %w", err)
	}
	var extra interface{}
	if err := decoder.Decode(&extra); err != io.EOF {
		return s, fmt.Errorf("invalid trailing schedule content")
	}
	if s.Timezone != "" {
		if _, err := time.LoadLocation(s.Timezone); err != nil {
			return s, fmt.Errorf("invalid schedule timezone")
		}
	}
	if len(s.Windows) == 0 || len(s.Windows) > 7 {
		return s, fmt.Errorf("schedule must have 1 to 7 windows")
	}
	for _, w := range s.Windows {
		if !freshnessTime.MatchString(w.Start) {
			return s, fmt.Errorf("invalid window start")
		}
		if !freshnessTime.MatchString(w.End) {
			return s, fmt.Errorf("invalid window end")
		}
		if w.Start == w.End && w.Start != "00:00" {
			return s, fmt.Errorf("equal window times are only allowed for 00:00 full-day")
		}
		if len(w.Days) == 0 || len(w.Days) > 7 {
			return s, fmt.Errorf("window days must contain 1 to 7 weekdays")
		}
		seen := map[int]bool{}
		for _, d := range w.Days {
			if d < 0 || d > 6 || seen[d] {
				return s, fmt.Errorf("weekdays must be unique integers 0 through 6")
			}
			seen[d] = true
		}
	}
	return s, nil
}

// Split overnight windows because the rule engine matches the current weekday.
func (s freshnessSchedule) ruleWindows() (starts, ends []string, days [][]string) {
	add := func(start, end string, ds []int) {
		starts = append(starts, start)
		ends = append(ends, end)
		var d []string
		for _, v := range ds {
			d = append(d, strconv.Itoa(v))
		}
		days = append(days, d)
	}
	for _, w := range s.Windows {
		if w.Start > w.End {
			add(w.Start, "24:00", w.Days)
			if w.End != "00:00" {
				next := make([]int, 0, len(w.Days))
				for _, d := range w.Days {
					next = append(next, (d+1)%7)
				}
				add("00:00", w.End, next)
			}
		} else {
			add(w.Start, w.End, w.Days)
		}
	}
	return
}
