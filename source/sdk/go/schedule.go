package hatua

import (
	"regexp"
	"strconv"
	"strings"
)

// The grammar a `core.schedule` cron is held to, and nothing a cron library
// adds to it: macros, `L`, `W`, `#` and `?` are read differently by different
// libraries, so two runners would fire at different times (ADR-0044).
//
// The mirror of packages/model/src/schedule.ts, pattern for pattern.

// cronField is the numbers one field holds and the names that may stand for
// them: the nth name is `min` + n.
type cronField struct {
	min, max int
	names    []string
}

var cronFields = []cronField{
	{min: 0, max: 59},
	{min: 0, max: 23},
	{min: 1, max: 31},
	{min: 1, max: 12, names: []string{
		"JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC",
	}},
	{min: 0, max: 7, names: []string{"SUN", "MON", "TUE", "WED", "THU", "FRI", "SAT"}},
}

// cronItem is `*`, a value or a range, then an optional step. The letters are
// spelled out in both cases: case folding maps U+017F to `S`, which would read
// `ſUN` as a Sunday.
var cronItem = regexp.MustCompile(
	`^(?:\*|([0-9]{1,2}|[A-Za-z]{3})(?:-([0-9]{1,2}|[A-Za-z]{3}))?)(?:/([0-9]{1,2}))?$`)

func validCron(cron string) bool {
	parts := strings.FieldsFunc(cron, func(r rune) bool { return r == ' ' || r == '\t' })
	if len(parts) != len(cronFields) {
		return false
	}
	for i, field := range cronFields {
		for _, item := range strings.Split(parts[i], ",") {
			if !field.holds(item) {
				return false
			}
		}
	}
	return true
}

func (f cronField) holds(item string) bool {
	match := cronItem.FindStringSubmatch(item)
	if match == nil {
		return false
	}
	low, high, step := match[1], match[2], match[3]
	if step != "" {
		// A step counts through a range, and a lone value is not one.
		if low != "" && high == "" {
			return false
		}
		if n, _ := strconv.Atoi(step); n < 1 || n > f.max {
			return false
		}
	}
	if low == "" {
		return true
	}
	if high == "" {
		high = low
	}
	from, to := f.value(low), f.value(high)
	return f.min <= from && from <= to && to <= f.max
}

// value is the number an item's bound stands for, or -1 for a name the field
// does not have.
func (f cronField) value(bound string) int {
	if n, err := strconv.Atoi(bound); err == nil {
		return n
	}
	for i, name := range f.names {
		if name == strings.ToUpper(bound) {
			return f.min + i
		}
	}
	return -1
}
