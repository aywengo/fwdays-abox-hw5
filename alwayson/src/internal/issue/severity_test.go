package issue

import "testing"

func TestFromBlastBoundaries(t *testing.T) {
	const warn, crit = 0.2, 0.5
	cases := []struct {
		blast float64
		want  Severity
	}{
		{0, Info},
		{0.199999, Info},
		{0.2, Warning},
		{0.499999, Warning},
		{0.5, Critical},
		{1, Critical},
	}
	for _, tc := range cases {
		if got := FromBlast(tc.blast, warn, crit); got != tc.want {
			t.Errorf("FromBlast(%v) = %s, want %s", tc.blast, got, tc.want)
		}
	}
}

func TestClampAllDirections(t *testing.T) {
	cases := []struct {
		start, model, want Severity
	}{
		{Info, Info, Info},
		{Info, Warning, Warning},
		{Info, Critical, Warning},
		{Warning, Info, Info},
		{Warning, Warning, Warning},
		{Warning, Critical, Critical},
		{Critical, Critical, Critical},
		{Critical, Warning, Warning},
		{Critical, Info, Warning},
	}
	for _, tc := range cases {
		if got := Clamp(tc.start, tc.model); got != tc.want {
			t.Errorf("Clamp(%s, %s) = %s, want %s", tc.start, tc.model, got, tc.want)
		}
	}
}

func TestParseSeverity(t *testing.T) {
	if s, ok := ParseSeverity("CRITICAL"); !ok || s != Critical {
		t.Fatalf("ParseSeverity(CRITICAL) = %s, %v", s, ok)
	}
	if s, ok := ParseSeverity("warn"); !ok || s != Warning {
		t.Fatalf("ParseSeverity(warn) = %s, %v", s, ok)
	}
	if _, ok := ParseSeverity("fatal"); ok {
		t.Fatal("expected fatal to be rejected")
	}
}
