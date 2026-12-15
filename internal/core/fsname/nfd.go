package fsname

import (
	"sort"
	"unicode/utf8"
)

// Hangul syllable decomposition constants (The Unicode Standard, section 3.12).
const (
	hangulS = 0xAC00
	hangulL = 0x1100
	hangulV = 0x1161
	hangulT = 0x11A7
	countV  = 21
	countT  = 28
	countN  = countV * countT
	countS  = 19 * countN
)

// NFD is s in Unicode Normalization Form D (canonical decomposition, then canonical ordering
// of combining marks), from the tables in nfd_table.go (Unicode unicodeVersion). Two strings
// are canonically equivalent exactly when their NFD forms are equal, which is how macOS file
// systems compare names: "café" spelt with U+00E9 and with "e" and U+0301 have one NFD form.
// It is linear in the length of s; an ASCII string is returned as it is. Invalid UTF-8 is kept
// byte for byte (each bad byte decodes as U+FFFD for ordering, and is written back unchanged).
func NFD(s string) string { return nfd(s, nil) }

// nfd is NFD; ops, when not nil, counts the steps of canonical ordering (tests bound it).
func nfd(s string, ops *int) string {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			ascii = false
			break
		}
	}
	if ascii {
		return s
	}
	out := make([]unit, 0, len(s))
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			out = append(out, unit{r: r, raw: s[i : i+1]})
			i++
			continue
		}
		i += n
		switch {
		case r >= hangulS && r < hangulS+countS:
			idx := r - hangulS
			out = append(out, unit{r: hangulL + idx/countN}, unit{r: hangulV + (idx%countN)/countT})
			if t := idx % countT; t != 0 {
				out = append(out, unit{r: hangulT + t})
			}
		default:
			if d, ok := decomposition(r); ok {
				for _, dr := range d {
					out = append(out, unit{r: dr})
				}
			} else {
				out = append(out, unit{r: r})
			}
		}
	}
	// Canonical ordering: within each run of combining marks (class not 0), a stable sort by
	// class. A short run (the usual one or two marks) is insertion-sorted; a longer one is
	// counting-sorted by class (256 classes), so the whole is linear in the length of s,
	// however many marks are stacked.
	for i := 0; i < len(out); {
		if class(out[i].r) == 0 {
			i++
			continue
		}
		j := i
		for j < len(out) && class(out[j].r) != 0 {
			j++
		}
		sortRun(out[i:j], ops)
		i = j
	}
	b := make([]byte, 0, len(s)+len(s)/2)
	for _, u := range out {
		if u.raw != "" {
			b = append(b, u.raw...)
		} else {
			b = utf8.AppendRune(b, u.r)
		}
	}
	return string(b)
}

// unit is one character of NFD's output: r, or the original byte of an invalid sequence.
type unit struct {
	r   rune
	raw string // the original bytes of an invalid sequence, else ""
}

// shortRun is the longest run of combining marks insertion-sorted; longer ones are
// counting-sorted.
const shortRun = 8

// sortRun sorts run, all combining marks, stably by class; ops counts its steps.
func sortRun(run []unit, ops *int) {
	step := func() {
		if ops != nil {
			*ops++
		}
	}
	if len(run) <= shortRun {
		for i := 1; i < len(run); i++ {
			for j := i; j > 0; j-- {
				step()
				if class(run[j-1].r) <= class(run[j].r) {
					break
				}
				run[j], run[j-1] = run[j-1], run[j]
			}
		}
		return
	}
	var count [257]int
	for _, u := range run {
		step()
		count[int(class(u.r))+1]++
	}
	for c := 1; c < len(count); c++ {
		count[c] += count[c-1]
	}
	sorted := make([]unit, len(run))
	for _, u := range run {
		step()
		c := class(u.r)
		sorted[count[c]] = u
		count[c]++
	}
	copy(run, sorted)
}

// decomposition is r's full canonical decomposition, if it has one.
func decomposition(r rune) (string, bool) {
	i := sort.Search(len(decompositions), func(i int) bool { return decompositions[i].r >= r })
	if i < len(decompositions) && decompositions[i].r == r {
		return decompositions[i].d, true
	}
	return "", false
}

// class is r's canonical combining class.
func class(r rune) uint8 {
	i := sort.Search(len(combiningClasses), func(i int) bool { return combiningClasses[i].r >= r })
	if i < len(combiningClasses) && combiningClasses[i].r == r {
		return combiningClasses[i].c
	}
	return 0
}
