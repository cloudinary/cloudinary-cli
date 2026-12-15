package urlcmd

// This file is in internal/commands/learn and internal/commands/urlcmd, the same apart from the
// package clause: the two packages do not import each other, and a test helper is not worth a
// package of its own. Keep the two copies the same.

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// txProblems returns how the transformation tx breaks the rules the CLI teaches (cld learn):
// a component with both f_ and q_; w_ or h_ without c_ in the same component; fl_layer_apply
// beside l_ or u_; an l_ or u_ component with no fl_layer_apply after it; parameters out of
// alphabetical order; f_ or q_ components that are not the last ones. It returns nil for a
// transformation that keeps them.
func txProblems(tx string) []string {
	var out []string
	comps := strings.Split(tx, "/")
	names := make([]map[string]bool, len(comps))
	for i, comp := range comps {
		params := strings.Split(comp, ",")
		names[i] = map[string]bool{}
		for _, p := range params {
			if p == "" {
				out = append(out, "empty component or parameter in "+comp)
				continue
			}
			name, _, _ := strings.Cut(p, "_")
			names[i][name] = true
			if p == "fl_layer_apply" {
				names[i]["fl_layer_apply"] = true
			}
		}
		n := names[i]
		if n["f"] && n["q"] {
			out = append(out, comp+": f_ and q_ in one component")
		}
		if (n["w"] || n["h"]) && !n["c"] {
			out = append(out, comp+": w_ or h_ without a crop mode")
		}
		if n["fl_layer_apply"] && (n["l"] || n["u"]) {
			out = append(out, comp+": fl_layer_apply beside l_ or u_")
		}
		if !slices.IsSorted(params) {
			out = append(out, comp+": parameters not in alphabetical order")
		}
	}
	for i := range comps {
		if names[i]["l"] || names[i]["u"] {
			applied := false
			for _, later := range names[i+1:] {
				applied = applied || later["fl_layer_apply"]
			}
			if !applied {
				out = append(out, comps[i]+": layer with no fl_layer_apply after it")
			}
		}
		if names[i]["f"] || names[i]["q"] {
			for _, later := range names[i+1:] {
				if !later["f"] && !later["q"] {
					out = append(out, tx+": f_ and q_ are not the last components")
					break
				}
			}
		}
	}
	return out
}

// cldURL matches `cld url <id> <transformation>` in text; the transformation may be quoted.
var cldURL = regexp.MustCompile(`cld url \S+ '?([^'\s)]+)'?`)

// urlTransformations returns every transformation that a `cld url` command line in text
// passes, leaving out flags and placeholders.
func urlTransformations(text string) []string {
	var out []string
	for _, m := range cldURL.FindAllStringSubmatch(text, -1) {
		if tx := strings.TrimRight(m[1], "."); !strings.HasPrefix(tx, "-") && !strings.Contains(tx, "<") {
			out = append(out, tx)
		}
	}
	return out
}

// checkTransformations fails t for each string in txs that breaks a rule. where names the source.
func checkTransformations(t *testing.T, where string, txs []string) {
	t.Helper()
	for _, tx := range txs {
		for _, p := range txProblems(tx) {
			t.Errorf("%s: %q: %s", where, tx, p)
		}
	}
}

// TestTxProblems checks the checker: each rule catches its own mistake and good strings pass.
func TestTxProblems(t *testing.T) {
	t.Parallel()
	for _, good := range []string{
		"c_fill,g_auto,h_400,w_400/f_auto/q_auto",
		"l_brand:logo/c_scale,w_100/fl_layer_apply,g_south_east,x_10,y_10",
		"t_square/f_auto/q_auto",
		"c_fill,h_200,w_300",
		"c_scale,w_300",
		"e_grayscale",
	} {
		if p := txProblems(good); p != nil {
			t.Errorf("%q: unexpected problems %q", good, p)
		}
	}
	for _, bad := range []string{
		"c_fill,w_400/f_auto,q_auto",       // f_ and q_ together
		"w_400",                            // size without a crop mode
		"c_fill/w_400,h_300",               // size in a component of its own
		"l_logo,fl_layer_apply",            // apply beside the layer
		"l_logo/c_scale,w_100",             // layer never applied
		"c_fill,w_400,h_400",               // out of order
		"f_auto/c_fill,h_400,w_400/q_auto", // optimisation not last
		"c_fill,h_1,w_1//f_auto",           // empty component
	} {
		if txProblems(bad) == nil {
			t.Errorf("%q: no problem found", bad)
		}
	}
	if got := urlTransformations("(cld url a c_scale,w_1) cld url b 't_x/f_auto' cld url c --json cld url <id> '<transformation>'"); !slices.Equal(got, []string{"c_scale,w_1", "t_x/f_auto"}) {
		t.Errorf("urlTransformations = %q", got)
	}
}
