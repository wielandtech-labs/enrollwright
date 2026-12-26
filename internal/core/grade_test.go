// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"encoding/json"
	"strings"
	"testing"
)

func mustGrade(t *testing.T, s string) Grade {
	t.Helper()
	g, err := ParseGrade(s)
	if err != nil {
		t.Fatalf("ParseGrade(%q): %v", s, err)
	}
	return g
}

func TestParseGradeAccepts(t *testing.T) {
	tests := map[string]string{
		"PK": "PK", "K": "K", "KG": "K", "0": "K",
		"01": "1", "02": "2", "03": "3", "04": "4", "05": "5", "06": "6",
		"07": "7", "08": "8", "09": "9", "10": "10", "11": "11", "12": "12",
		"1": "1", "2": "2", "3": "3", "4": "4", "5": "5", "6": "6",
		"7": "7", "8": "8", "9": "9",
	}
	for in, want := range tests {
		if got := mustGrade(t, in).String(); got != want {
			t.Errorf("ParseGrade(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseGradeRejects(t *testing.T) {
	for _, in := range []string{
		"", " ", "-1", "-2", "00", "000", "001", "010", "012", "13", "013", "99",
		"+1", "1.0", "1st", " 9", "9 ", "pk", "k", "kg", "PreK", "Grade 9", "٩",
	} {
		g, err := ParseGrade(in)
		if err == nil {
			t.Errorf("ParseGrade(%q) = %q, want an error", in, g)
		}
		if g.Valid() {
			t.Errorf("ParseGrade(%q) returned a valid grade with its error", in)
		}
	}
}

func TestParseGradeErrorHidesInput(t *testing.T) {
	_, err := ParseGrade("Marsh")
	if err == nil || strings.Contains(err.Error(), "Marsh") {
		t.Errorf("error = %v, want one that does not repeat the input", err)
	}
}

func TestGradeOrder(t *testing.T) {
	order := []string{"PK", "K", "1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12"}
	for i, a := range order {
		for j, b := range order {
			got := mustGrade(t, a).Compare(mustGrade(t, b))
			if (got < 0) != (i < j) || (got > 0) != (i > j) {
				t.Errorf("%s.Compare(%s) = %d", a, b, got)
			}
		}
		next, ok := mustGrade(t, a).Next()
		if i == len(order)-1 {
			if ok || next.Valid() {
				t.Errorf("%s.Next() = %q, %v, want no grade", a, next, ok)
			}
		} else if !ok || next.String() != order[i+1] {
			t.Errorf("%s.Next() = %q, %v, want %q", a, next, ok, order[i+1])
		}
	}
}

func TestGradeNotSet(t *testing.T) {
	var g Grade
	if g.Valid() || g.String() != "" {
		t.Errorf("zero grade: Valid = %v, String = %q", g.Valid(), g)
	}
	if _, ok := g.Next(); ok {
		t.Error("zero grade has a next grade")
	}
	if g.Compare(mustGrade(t, "PK")) >= 0 {
		t.Error("zero grade does not sort before PK")
	}
	if _, err := json.Marshal(g); err == nil {
		t.Error("zero grade was marshaled")
	}
}

func TestGradeJSON(t *testing.T) {
	for _, s := range []string{"PK", "K", "9", "12"} {
		want := mustGrade(t, s)
		data, err := json.Marshal(want)
		if err != nil || string(data) != `"`+s+`"` {
			t.Errorf("Marshal(%s) = %s, %v", s, data, err)
		}
		var got Grade
		if err := json.Unmarshal(data, &got); err != nil || got != want {
			t.Errorf("Unmarshal(%s) = %q, %v", data, got, err)
		}
	}
	var g Grade
	if err := json.Unmarshal([]byte(`"13"`), &g); err == nil {
		t.Error("unmarshaled an unknown grade")
	}
}

func TestGradYear(t *testing.T) {
	tests := []struct {
		grade string
		end   int
		want  int
	}{
		{"9", 2027, 2030},
		{"12", 2027, 2027},
		{"1", 2027, 2038},
		{"K", 2027, 2039},
		{"PK", 2027, 2040},
		{"9", 2028, 2031},
	}
	for _, tt := range tests {
		got, err := GradYear(mustGrade(t, tt.grade), tt.end)
		if err != nil || got != tt.want {
			t.Errorf("GradYear(%s, %d) = %d, %v, want %d", tt.grade, tt.end, got, err, tt.want)
		}
	}
	if _, err := GradYear(Grade{}, 2027); err == nil {
		t.Error("GradYear accepted a grade that is not set")
	}
	for _, end := range []int{0, 27, -2027, 20270} {
		if _, err := GradYear(mustGrade(t, "9"), end); err == nil {
			t.Errorf("GradYear accepted the year %d", end)
		}
	}
}
