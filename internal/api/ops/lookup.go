package ops

import (
	"slices"
	"sort"
)

// The lookups below search the generated table directly: Operations is sorted by group and
// then name, and groupInfos by name, so nothing is built at package initialisation or on
// first use.

// Groups returns every group, sorted by name.
func Groups() []GroupInfo {
	return slices.Clone(groupInfos[:])
}

// Find returns the operation called name, or with name as an alias, in group.
func Find(group, name string) (*Operation, bool) {
	lo, hi := groupRange(group)
	i := lo + sort.Search(hi-lo, func(i int) bool { return Operations[lo+i].Name >= name })
	if i < hi && Operations[i].Name == name {
		return &Operations[i], true
	}
	for i := lo; i < hi; i++ {
		if slices.Contains(Operations[i].Aliases, name) {
			return &Operations[i], true
		}
	}
	return nil, false
}

// InGroup returns the operations of group, sorted by name; nil if there is no such group.
func InGroup(group string) []Operation {
	lo, hi := groupRange(group)
	if lo == hi {
		return nil
	}
	return Operations[lo:hi:hi]
}

// ByID returns the operation with the description's operationId id.
func ByID(id string) (*Operation, bool) {
	for i := range Operations {
		if Operations[i].ID == id {
			return &Operations[i], true
		}
	}
	return nil, false
}

// groupRange returns the half-open range of Operations in group.
func groupRange(group string) (lo, hi int) {
	n := len(Operations)
	lo = sort.Search(n, func(i int) bool { return Operations[i].Group >= group })
	hi = lo + sort.Search(n-lo, func(i int) bool { return Operations[lo+i].Group > group })
	return lo, hi
}
