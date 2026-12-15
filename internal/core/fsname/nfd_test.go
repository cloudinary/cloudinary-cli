package fsname

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// NFD equals Python's unicodedata.normalize("NFD") on a recorded corpus of 3,000 strings that
// mix precomposed letters, combining marks in every order, Hangul syllables and jamo, Greek
// (U+037E, U+1FEF), Cyrillic, CJK, Hebrew and Tibetan marks and singletons; and a string and
// its NFC form have one NFD form.
func TestNFDMatchesPython(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "nfd_corpus.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Unicode string
		Cases   []struct{ In, NFD, NFC string }
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Unicode != unicodeVersion {
		t.Fatalf("corpus Unicode %s, tables %s", doc.Unicode, unicodeVersion)
	}
	if len(doc.Cases) < 3000 {
		t.Fatalf("%d cases", len(doc.Cases))
	}
	for _, c := range doc.Cases {
		if got := NFD(c.In); got != c.NFD {
			t.Errorf("NFD(%+q) = %+q, want %+q", c.In, got, c.NFD)
		}
		if got := NFD(c.NFC); got != c.NFD {
			t.Errorf("NFD(NFC %+q) = %+q, want %+q", c.NFC, got, c.NFD)
		}
	}
}

func TestNFD(t *testing.T) {
	for in, want := range map[string]string{
		"abc":     "abc",
		"café":    "café",
		"café":   "café",
		"한":       "한",
		"가":       "가",
		"ǖ":       "ǖ",
		"ậ":     "ậ",
		"ậ":     "ậ",    // reordered by class
		";":       ";",      // GREEK QUESTION MARK is a singleton
		"`":       "`",      // GREEK VARIA too
		"Å":       "Å",     // ANGSTROM SIGN
		"x\xffy":  "x\xffy", // invalid UTF-8 kept
		"é\xff́e": "é\xff́e",
		"日本語":     "日本語",
	} {
		if got := NFD(in); got != want {
			t.Errorf("NFD(%+q) = %+q, want %+q", in, got, want)
		}
	}
}

// The tables are sorted (binary search depends on it) and already decomposed.
func TestNFDTables(t *testing.T) {
	for i := 1; i < len(decompositions); i++ {
		if decompositions[i-1].r >= decompositions[i].r {
			t.Fatalf("decompositions not sorted at %d", i)
		}
	}
	for i := 1; i < len(combiningClasses); i++ {
		if combiningClasses[i-1].r >= combiningClasses[i].r {
			t.Fatalf("combiningClasses not sorted at %d", i)
		}
	}
	for _, d := range decompositions {
		for _, r := range d.d {
			if _, ok := decomposition(r); ok {
				t.Errorf("%U decomposes to %U, which decomposes again", d.r, r)
			}
		}
	}
}

// Canonical ordering is linear: 10,000 marks of two classes, alternating, on one letter take at
// most two steps each (a counting sort), and come out in class order, stably.
func TestNFDLongMarkRunIsLinear(t *testing.T) {
	const n = 10000
	in := []rune{'a'}
	for i := 0; i < n; i++ {
		if i%2 == 0 {
			in = append(in, 0x0301) // class 230
		} else {
			in = append(in, 0x0323) // class 220
		}
	}
	ops := 0
	got := []rune(nfd(string(in), &ops))
	if ops > 2*n {
		t.Errorf("%d steps for %d marks", ops, n)
	}
	if len(got) != n+1 || got[0] != 'a' || got[1] != 0x0323 || got[n/2] != 0x0323 || got[n/2+1] != 0x0301 || got[n] != 0x0301 {
		t.Errorf("not in class order: %U %U %U", got[1], got[n/2+1], got[n])
	}
	// Short runs, the usual case, still sort (insertion).
	ops = 0
	if got := nfd("ậ", &ops); got != "ậ" || ops > 3 {
		t.Errorf("%+q in %d steps", got, ops)
	}
}
