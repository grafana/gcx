package gcp

import "sort"

func sortStrings(s []string) { sort.Strings(s) }

func sortScopes(s []Scope) {
	sort.Slice(s, func(i, j int) bool {
		if s[i].Kind != s[j].Kind {
			return s[i].Kind < s[j].Kind
		}
		return s[i].ID < s[j].ID
	})
}
