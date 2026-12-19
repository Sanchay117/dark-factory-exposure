package engine

import "strings"

// Ecosystems, in name order.
const (
	Plain = "plain"
	Wren  = "wren"
	Heron = "heron"
	Crane = "crane"
)

const (
	ecoPlain uint8 = iota
	ecoWren
	ecoHeron
	ecoCrane
)

var ecoCode = map[string]uint8{Plain: ecoPlain, Wren: ecoWren, Heron: ecoHeron, Crane: ecoCrane}

// ValidEcosystem reports whether e is one of the four ecosystems.
func ValidEcosystem(e string) bool {
	_, ok := ecoCode[e]
	return ok
}

// MaxVersionLen is the longest version text (stage 2, Versions).
const MaxVersionLen = 64

// Version is a version of one ecosystem: the text as written and what it sorts by.
type Version struct {
	eco    uint8
	text   string
	nums   []int64 // plain, wren: MAJOR MINOR PATCH; heron: epoch then release; crane: epoch
	hasPre bool    // wren
	pre    []preID // wren
	rank   int8    // heron suffix kind: dev 0, a 1, b 2, rc 3, none 4, post 5
	sufN   int64   // heron suffix number
	up     []run   // crane upstream
	rev    []run   // crane revision
}

type preID struct {
	numeric bool
	n       int64
	s       string
}

type run struct {
	letters string
	digits  int64
}

// String is the text as written.
func (v Version) String() string { return v.text }

// Same reports whether a and b are the same version, however written.
func Same(a, b Version) bool { return Compare(a, b) == 0 }

// ParseVersion parses text as a version of ecosystem eco (stage 2, Versions).
func ParseVersion(eco, s string) (Version, bool) {
	code, ok := ecoCode[eco]
	if !ok || len(s) == 0 || len(s) > MaxVersionLen {
		return Version{}, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return Version{}, false
		}
	}
	v := Version{eco: code, text: s}
	switch code {
	case ecoPlain:
		ok = parsePlain(s, &v)
	case ecoWren:
		ok = parseWren(s, &v)
	case ecoHeron:
		ok = parseHeron(s, &v)
	default:
		ok = parseCrane(s, &v)
	}
	if !ok {
		return Version{}, false
	}
	return v, true
}

// number parses a number: decimal, 1 to 9 digits, no leading zero except "0".
func number(s string) (int64, bool) {
	if len(s) == 0 || len(s) > 9 || (len(s) > 1 && s[0] == '0') {
		return 0, false
	}
	var n int64
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		n = n*10 + int64(s[i]-'0')
	}
	return n, true
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isAlnumHyphen(c byte) bool {
	return isDigit(c) || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-'
}

func parseTriple(s string) ([]int64, bool) {
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return nil, false
	}
	out := make([]int64, 3)
	for i, p := range parts {
		n, ok := number(p)
		if !ok {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}

func parsePlain(s string, v *Version) bool {
	nums, ok := parseTriple(s)
	v.nums = nums
	return ok
}

// identifiers checks one or more dot-separated identifiers of [0-9A-Za-z-].
func identifiers(s string) ([]string, bool) {
	ids := strings.Split(s, ".")
	for _, id := range ids {
		if id == "" {
			return nil, false
		}
		for i := 0; i < len(id); i++ {
			if !isAlnumHyphen(id[i]) {
				return nil, false
			}
		}
	}
	return ids, true
}

func parseWren(s string, v *Version) bool {
	main, build, hasBuild := strings.Cut(s, "+")
	if hasBuild {
		if _, ok := identifiers(build); !ok {
			return false
		}
	}
	core, pre, hasPre := strings.Cut(main, "-")
	nums, ok := parseTriple(core)
	if !ok {
		return false
	}
	v.nums, v.hasPre = nums, hasPre
	if !hasPre {
		return true
	}
	ids, ok := identifiers(pre)
	if !ok {
		return false
	}
	for _, id := range ids {
		allDigits := true
		for i := 0; i < len(id); i++ {
			if !isDigit(id[i]) {
				allDigits = false
				break
			}
		}
		if allDigits {
			n, ok := number(id)
			if !ok {
				return false
			}
			v.pre = append(v.pre, preID{numeric: true, n: n})
		} else {
			v.pre = append(v.pre, preID{s: id})
		}
	}
	return true
}

func parseHeron(s string, v *Version) bool {
	var epoch int64
	if head, rest, found := strings.Cut(s, "!"); found {
		n, ok := number(head)
		if !ok {
			return false
		}
		epoch, s = n, rest
	}
	v.nums = []int64{epoch}
	i := 0
	for {
		j := i
		for j < len(s) && isDigit(s[j]) {
			j++
		}
		n, ok := number(s[i:j])
		if !ok || len(v.nums) == 6 {
			return false
		}
		v.nums = append(v.nums, n)
		i = j
		if i+1 < len(s) && s[i] == '.' && isDigit(s[i+1]) {
			i++
			continue
		}
		break
	}
	suffix := s[i:]
	v.rank = 4
	if suffix == "" {
		return true
	}
	for _, k := range []struct {
		prefix string
		rank   int8
	}{{".dev", 0}, {"a", 1}, {"b", 2}, {"rc", 3}, {".post", 5}} {
		if strings.HasPrefix(suffix, k.prefix) {
			n, ok := number(suffix[len(k.prefix):])
			if !ok {
				return false
			}
			v.rank, v.sufN = k.rank, n
			return true
		}
	}
	return false
}

func isCraneChar(c byte) bool {
	return isDigit(c) || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '.' || c == '+' || c == '~'
}

// craneRuns splits a crane part into (non-digit run, digit run) pairs.
func craneRuns(s string) ([]run, bool) {
	if s == "" {
		return nil, false
	}
	var out []run
	i := 0
	for i < len(s) {
		j := i
		for j < len(s) && !isDigit(s[j]) {
			if !isCraneChar(s[j]) {
				return nil, false
			}
			j++
		}
		k := j
		for k < len(s) && isDigit(s[k]) {
			k++
		}
		if k-j > 9 {
			return nil, false
		}
		var n int64
		for _, c := range []byte(s[j:k]) {
			n = n*10 + int64(c-'0')
		}
		out = append(out, run{letters: s[i:j], digits: n})
		i = k
	}
	return out, true
}

func parseCrane(s string, v *Version) bool {
	var epoch int64
	if head, rest, found := strings.Cut(s, ":"); found {
		n, ok := number(head)
		if !ok {
			return false
		}
		epoch, s = n, rest
	}
	upstream, revision, hasRev := strings.Cut(s, "-")
	if upstream == "" || !isDigit(upstream[0]) || (hasRev && revision == "") {
		return false
	}
	up, ok := craneRuns(upstream)
	if !ok {
		return false
	}
	if !hasRev {
		revision = "0"
	}
	rev, ok := craneRuns(revision)
	if !ok {
		return false
	}
	v.nums, v.up, v.rev = []int64{epoch}, up, rev
	return true
}

// Compare returns -1, 0 or 1 as a is older than, the same as or newer than b; both must
// be versions of one ecosystem.
func Compare(a, b Version) int {
	switch a.eco {
	case ecoPlain:
		return cmpNums(a.nums, b.nums)
	case ecoWren:
		if c := cmpNums(a.nums, b.nums); c != 0 {
			return c
		}
		if a.hasPre != b.hasPre {
			if a.hasPre {
				return -1
			}
			return 1
		}
		return cmpPre(a.pre, b.pre)
	case ecoHeron:
		if c := cmp64(a.nums[0], b.nums[0]); c != 0 {
			return c
		}
		if c := cmpNums(a.nums[1:], b.nums[1:]); c != 0 {
			return c
		}
		if c := cmp64(int64(a.rank), int64(b.rank)); c != 0 {
			return c
		}
		return cmp64(a.sufN, b.sufN)
	default:
		if c := cmp64(a.nums[0], b.nums[0]); c != 0 {
			return c
		}
		if c := cmpRuns(a.up, b.up); c != 0 {
			return c
		}
		return cmpRuns(a.rev, b.rev)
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

// cmpNums compares component by component, the shorter taken as followed by zeros.
func cmpNums(a, b []int64) int {
	n := len(a)
	if len(b) > n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		var x, y int64
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return cmp64(x, y)
		}
	}
	return 0
}

func cmpPre(a, b []preID) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		x, y := a[i], b[i]
		switch {
		case x.numeric && y.numeric:
			if c := cmp64(x.n, y.n); c != 0 {
				return c
			}
		case x.numeric != y.numeric:
			if x.numeric {
				return 1
			}
			return -1
		default:
			if c := strings.Compare(x.s, y.s); c != 0 {
				return c
			}
		}
	}
	return cmp64(int64(len(a)), int64(len(b)))
}

// craneWeight orders crane non-digit characters: ~ < end of run < letters < . < +.
func craneWeight(s string, i int) int {
	if i >= len(s) {
		return 0
	}
	switch c := s[i]; c {
	case '~':
		return -1
	case '.':
		return 300
	case '+':
		return 301
	default:
		return int(c)
	}
}

func cmpRuns(a, b []run) int {
	n := len(a)
	if len(b) > n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		var x, y run
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		for j := 0; j < len(x.letters) || j < len(y.letters); j++ {
			if wx, wy := craneWeight(x.letters, j), craneWeight(y.letters, j); wx != wy {
				if wx < wy {
					return -1
				}
				return 1
			}
		}
		if c := cmp64(x.digits, y.digits); c != 0 {
			return c
		}
	}
	return 0
}

// Range is an affected range of one ecosystem: Introduced inclusive, Fixed exclusive.
type Range struct{ Introduced, Fixed *Version }

// ParseRange parses a range's bounds in eco; both set requires introduced older than fixed.
func ParseRange(eco string, introduced, fixed *string) (Range, bool) {
	if !ValidEcosystem(eco) {
		return Range{}, false
	}
	var r Range
	if introduced != nil {
		v, ok := ParseVersion(eco, *introduced)
		if !ok {
			return Range{}, false
		}
		r.Introduced = &v
	}
	if fixed != nil {
		v, ok := ParseVersion(eco, *fixed)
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
