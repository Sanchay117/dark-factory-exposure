package engine

import (
	"strings"
	"testing"
)

func TestVersionGrammar(t *testing.T) {
	valid := map[string][]string{
		Plain: {"0.0.0", "1.10.0", "999999999.0.1"},
		Wren: {"1.4.0", "1.4.0-rc.2", "1.4.0+exp.7", "1.4.0-rc.2+exp.7", "1.0.0-alpha-1", "1.0.0-0",
			"1.0.0+001", "1.0.0-a.b.c", "1.0.0--", "1.0.0-0a", "1.0.0+build.0123456789012", "1.0.0-x-y+z-w"},
		Heron: {"2.0", "1.4.2", "1!0.3", "2.0rc1", "2.0.post3", "3.1.dev0", "1", "1.2.3.4.5", "0!1.0a0",
			"2.0b2", "999999999!1"},
		Crane: {"1.2", "1.2-3", "2:0.9~rc1-1", "1.10+dfsg.1", "1.02", "0:1.0-0", "1~", "1.0+", "1a",
			"1.0-00", "1.0-1~bpo1", "000000001", "1.0-a", "1+2.3~4"},
	}
	invalid := map[string][]string{
		Plain: {"", "1.0", "1.0.0.0", "01.0.0", "1.0.0-rc1", "v1.0.0", "1000000000.0.0", " 1.0.0"},
		Wren: {"1.0", "01.0.0", "1.0.0-", "1.0.0+", "1.0.0-01", "1.0.0-a..b", "1.0.0-a_b", "1.0.0+a+b",
			"1.0.0-rc.1+", "v1.0.0", "1.0.0-1234567890", "1.0.0-.a", "1.0.0-a.", "1.0.0+a..b", "1.0.0 "},
		Heron: {"1.2.3.4.5.6", "01.0", "2.0.rc1", "2.0-1", "2.0rc", "2.0post1", "2.0.dev", "a1.0", "1!",
			"!1.0", "01!1.0", "2.0rc1.post1", "2.0RC1", "1.0.", ".1.0", "1..0", "2.0a01", "1.0.post",
			"1!2!3", "1000000000", "2.0c1"},
		Crane: {"a1.0", "1.0-", "1.0-1-2", "1:2:3", "01:1.0", "1.0_1", "1.0 1", "1234567890",
			"1.0-1234567890", ":1.0", "-1", "", "1.0:1", "~1", "1.0-1:2", "1.0-é"},
	}
	for eco, texts := range valid {
		for _, s := range texts {
			if v, ok := ParseVersion(eco, s); !ok || v.String() != s {
				t.Errorf("%s %q refused", eco, s)
			}
		}
	}
	for eco, texts := range invalid {
		for _, s := range texts {
			if _, ok := ParseVersion(eco, s); ok {
				t.Errorf("%s %q accepted", eco, s)
			}
		}
	}
	long := "1.0.0+" + strings.Repeat("a", 58) // 64 characters
	if _, ok := ParseVersion(Wren, long); !ok {
		t.Error("64 characters refused")
	}
	if _, ok := ParseVersion(Wren, long+"a"); ok {
		t.Error("65 characters accepted")
	}
	if _, ok := ParseVersion("npm", "1.0.0"); ok {
		t.Error("unknown ecosystem accepted")
	}
	if _, ok := ParseVersion("", "1.0.0"); ok {
		t.Error("empty ecosystem accepted")
	}
}

// ascending lists versions oldest first; each group within a step is the same version.
func checkOrder(t *testing.T, eco string, ascending [][]string) {
	t.Helper()
	for i, group := range ascending {
		for _, a := range group {
			va, ok := ParseVersion(eco, a)
			if !ok {
				t.Fatalf("%s %q refused", eco, a)
			}
			for j, other := range ascending {
				for _, b := range other {
					vb, _ := ParseVersion(eco, b)
					want := cmp64(int64(i), int64(j))
					if got := Compare(va, vb); got != want {
						t.Errorf("%s Compare(%q, %q) = %d, want %d", eco, a, b, got, want)
					}
				}
			}
		}
	}
}

func TestPlainOrder(t *testing.T) {
	checkOrder(t, Plain, [][]string{{"0.0.0"}, {"0.0.1"}, {"1.2.9"}, {"1.2.10"}, {"1.9.0"}, {"1.10.0"}, {"2.0.0"}})
}

func TestWrenOrder(t *testing.T) {
	checkOrder(t, Wren, [][]string{
		{"0.9.9"},
		{"1.0.0-Beta"}, // uppercase sorts before lowercase as a string
		{"1.0.0-alpha"},
		{"1.0.0-alpha.beta"}, // alphanumeric is older than numeric
		{"1.0.0-alpha.1", "1.0.0-alpha.1+b7"},
		{"1.0.0-alpha.1.x"}, // longer with an equal prefix is newer
		{"1.0.0-alpha.2"},
		{"1.0.0-alpha.10"},
		{"1.0.0-alpha-1"}, // "alpha" is a prefix of "alpha-1", so every alpha.* is older
		{"1.0.0-beta"},
		{"1.0.0-beta.2"},
		{"1.0.0-beta.11"},
		{"1.0.0-rc.1", "1.0.0-rc.1+build.9"},
		{"1.0.0-0"},
		{"1.0.0-1"}, // numeric is newer than any alphanumeric
		{"1.0.0-2"},
		{"1.0.0", "1.0.0+a", "1.0.0+b.2"}, // no pre-release is newer; build ignored
		{"1.0.1-alpha"},
		{"1.0.1"},
		{"1.10.0-rc.1"},
		{"1.10.0"},
	})
}

func TestHeronOrder(t *testing.T) {
	checkOrder(t, Heron, [][]string{
		{"0.9"},
		{"1.0.dev0", "1.0.0.dev0"},
		{"1.0.dev3"},
		{"1.0a1", "1.0.0a1"},
		{"1.0a2"},
		{"1.0a10"},
		{"1.0b1"},
		{"1.0rc1"},
		{"1", "1.0", "1.0.0", "0!1.0", "1.0.0.0.0"},
		{"1.0.post1", "1.0.0.post1"},
		{"1.0.1.dev0"},
		{"1.0.1"},
		{"1.1"},
		{"1.10"},
		{"2.0", "2"},
		{"999999999.9"},
		{"1!0.1", "1!0.1.0"},
		{"2!0.0.dev0"},
	})
}

func TestCraneOrder(t *testing.T) {
	checkOrder(t, Crane, [][]string{
		{"0.9"},
		{"1.0~~"},
		{"1.0~"},
		{"1.0~a"},
		{"1.0~rc1-1"},
		{"1.0", "1.00", "0:1.0", "1.0-0", "1.0-00", "0:1.00-0"},
		{"1.0-1", "1.0-01"},
		{"1.0-1+b1"}, // + is newer than the end of a run
		{"1.0-2"},
		{"1.0a"},    // a letter is older than "."
		{"1.0.1-1"}, // "." is older than "+"
		{"1.0+dfsg1-1"},
		{"1.2"},
		{"1.10+dfsg.1"},
		{"2"},
		{"1:0.1", "1:0.1-0"},
	})
}

func TestRangesPerEcosystem(t *testing.T) {
	r, ok := ParseRange(Heron, sp("2.0"), sp("2.1"))
	if !ok {
		t.Fatal("heron range refused")
	}
	for s, want := range map[string]bool{"1.9": false, "2": true, "2.0.0": true, "2.1.dev0": true, "2.1": false, "2.1.0": false} {
		v, _ := ParseVersion(Heron, s)
		if r.Contains(v) != want {
			t.Errorf("heron [2.0,2.1) contains %s != %v", s, want)
		}
	}
	if _, ok := ParseRange(Heron, sp("2.0"), sp("2.0.0")); ok {
		t.Error("introduced the same as fixed accepted")
	}
	if _, ok := ParseRange(Crane, sp("1.0-1"), sp("1.0-0")); ok {
		t.Error("introduced newer than fixed accepted")
	}
	if _, ok := ParseRange(Wren, sp("1.0"), nil); ok {
		t.Error("bad bound accepted")
	}
	if _, ok := ParseRange("npm", nil, nil); ok {
		t.Error("unknown ecosystem accepted")
	}
}
