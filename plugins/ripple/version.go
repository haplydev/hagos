package main

import (
	"regexp"
	"strconv"
	"strings"
)

// version is a semver version: 2.24.0, or 3.0.0-beta.1.
type version struct {
	n   [3]int
	pre string
	s   string
}

var versionRe = regexp.MustCompile(`^v?(\d{1,9})\.(\d{1,9})\.(\d{1,9})(?:-([0-9A-Za-z.-]{1,64}))?(?:\+[0-9A-Za-z.-]{1,64})?$`)

func parseVersion(s string) (version, bool) {
	m := versionRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return version{}, false
	}
	v := version{pre: m[4], s: strings.TrimPrefix(strings.TrimSpace(s), "v")}
	for i := range 3 {
		v.n[i], _ = strconv.Atoi(m[i+1])
	}
	return v, true
}

func (v version) String() string { return v.s }

// less says if v comes before o. A prerelease comes before its release;
// two prereleases are compared as text, which is close enough here.
func (v version) less(o version) bool {
	if v.n != o.n {
		for i := range 3 {
			if v.n[i] != o.n[i] {
				return v.n[i] < o.n[i]
			}
		}
	}
	switch {
	case v.pre == o.pre:
		return false
	case v.pre == "":
		return false
	case o.pre == "":
		return true
	}
	return v.pre < o.pre
}

// specVersion is the lowest version a spec in package.json allows: 2.24.0
// for "^2.24.0", "~2.24.0", ">=2.24.0 <3" or "2.24.0". A spec like "2.x"
// or "*" gives none.
func specVersion(spec string) (version, bool) {
	spec = strings.TrimSpace(spec)
	if i := strings.Index(spec, "||"); i >= 0 {
		spec = strings.TrimSpace(spec[:i]) // the first range is the lowest, as people write them
	}
	first, _, _ := strings.Cut(spec, " ")
	first = strings.TrimLeft(first, "^~>=v")
	return parseVersion(first)
}
