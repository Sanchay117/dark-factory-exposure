package engine

import "strconv"

// Version is a MAJOR.MINOR.PATCH version (spec §3).
type Version struct{ Major, Minor, Patch int64 }

// ParseVersion parses a version strictly: three dot-separated components of 1 to 9 digits,
// no leading zero except "0" itself, and nothing else.
func ParseVersion(s string) (Version, bool) {
	var parts [3]int64
	idx, start := 0, 0
	for i := 0; i <= len(s); i++ {
		if i < len(s) && s[i] != '.' {
			if s[i] < '0' || s[i] > '9' {
				return Version{}, false
			}
			continue
		}
		if idx > 2 {
			return Version{}, false
		}
		n, ok := component(s[start:i])
		if !ok {
			return Version{}, false
		}
		parts[idx] = n
		idx++
		start = i + 1
	}
	if idx != 3 {
		return Version{}, false
	}
	return Version{parts[0], parts[1], parts[2]}, true
}

func component(s string) (int64, bool) {
	if len(s) == 0 || len(s) > 9 || (len(s) > 1 && s[0] == '0') {
		return 0, false
	}
	var n int64
	for i := 0; i < len(s); i++ {
		n = n*10 + int64(s[i]-'0')
	}
	return n, true
}

// String renders the canonical spelling.
func (v Version) String() string {
	return strconv.FormatInt(v.Major, 10) + "." + strconv.FormatInt(v.Minor, 10) + "." +
		strconv.FormatInt(v.Patch, 10)
}

// Compare returns -1, 0 or 1 as a is older than, equal to or newer than b.
func Compare(a, b Version) int {
	switch {
	case a.Major != b.Major:
		return cmp64(a.Major, b.Major)
	case a.Minor != b.Minor:
		return cmp64(a.Minor, b.Minor)
	default:
		return cmp64(a.Patch, b.Patch)
	}
}

func cmp64(a, b int64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// Range is an affected range: Introduced is inclusive, Fixed exclusive; nil is unbounded.
type Range struct{ Introduced, Fixed *Version }

// ParseRange parses a range's bounds; both set requires introduced older than fixed.
func ParseRange(introduced, fixed *string) (Range, bool) {
	var r Range
	if introduced != nil {
		v, ok := ParseVersion(*introduced)
		if !ok {
			return Range{}, false
		}
		r.Introduced = &v
	}
	if fixed != nil {
		v, ok := ParseVersion(*fixed)
		if !ok {
			return Range{}, false
		}
		r.Fixed = &v
	}
	if r.Introduced != nil && r.Fixed != nil && Compare(*r.Introduced, *r.Fixed) >= 0 {
		return Range{}, false
	}
	return r, true
}

// Contains reports whether v lies inside the range.
func (r Range) Contains(v Version) bool {
	return (r.Introduced == nil || Compare(v, *r.Introduced) >= 0) &&
		(r.Fixed == nil || Compare(v, *r.Fixed) < 0)
}
