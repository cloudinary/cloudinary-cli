package output

import "testing"

// TestMapStringsKeepsAfterData: the runner maps a result's strings before rendering it; the
// hook that must run after stdout is written survives that, and is not called by it.
func TestMapStringsKeepsAfterData(t *testing.T) {
	t.Parallel()
	calls := 0
	res := List(NewRecord("id", Field{Name: "id", Value: "a"}))
	res.AfterData = func() []string { calls++; return []string{"w"} }
	got := MapStrings(res, func(s string) string { return s })
	if calls != 0 {
		t.Fatalf("MapStrings ran AfterData %d times", calls)
	}
	if got.AfterData == nil {
		t.Fatal("MapStrings dropped AfterData")
	}
	if w := got.AfterData(); calls != 1 || len(w) != 1 || w[0] != "w" {
		t.Errorf("AfterData calls %d, warnings %v", calls, w)
	}
}
