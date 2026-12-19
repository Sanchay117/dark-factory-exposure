package engine

import (
	"bytes"
	"fmt"
	"math/rand"
	"reflect"
	"testing"
	"time"
)

func sp(s string) *string { return &s }
func ip(i int) *int       { return &i }

func mustV(t *testing.T, s string) Version {
	t.Helper()
	v, ok := ParseVersion(s)
	if !ok {
		t.Fatalf("ParseVersion(%q) failed", s)
	}
	return v
}

func TestParseVersion(t *testing.T) {
	good := map[string]Version{
		"0.0.0": {0, 0, 0}, "1.10.0": {1, 10, 0}, "999999999.0.1": {999999999, 0, 1},
		"10.20.30": {10, 20, 30},
	}
	for s, want := range good {
		v, ok := ParseVersion(s)
		if !ok || v != want || v.String() != s {
			t.Errorf("ParseVersion(%q) = %v %v", s, v, ok)
		}
	}
	for _, s := range []string{"", "1", "1.0", "1.0.0.0", "01.0.0", "1.00.0", "1.0.01", "1..0",
		".1.0", "1.0.", "1.0.a", " 1.0.0", "1.0.0 ", "+1.0.0", "-1.0.0", "1000000000.0.0",
		"1.0.0-rc1", "v1.0.0", "1,0,0", "１.0.0"} {
		if _, ok := ParseVersion(s); ok {
			t.Errorf("ParseVersion(%q) accepted", s)
		}
	}
}

func TestCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.10.0", "1.9.0", 1}, {"1.9.0", "1.10.0", -1}, {"2.0.0", "1.999.999", 1},
		{"1.2.3", "1.2.3", 0}, {"0.0.1", "0.0.0", 1}, {"1.2.10", "1.2.9", 1},
	}
	for _, c := range cases {
		if got := Compare(mustV(t, c.a), mustV(t, c.b)); got != c.want {
			t.Errorf("Compare(%s, %s) = %d", c.a, c.b, got)
		}
	}
}

func TestRanges(t *testing.T) {
	if _, ok := ParseRange(sp("1.2.0"), sp("1.2.0")); ok {
		t.Error("introduced == fixed accepted")
	}
	if _, ok := ParseRange(sp("1.3.0"), sp("1.2.0")); ok {
		t.Error("introduced > fixed accepted")
	}
	if _, ok := ParseRange(sp("1.2"), nil); ok {
		t.Error("bad introduced accepted")
	}
	r, ok := ParseRange(sp("1.0.0"), sp("1.2.0"))
	if !ok {
		t.Fatal("valid range refused")
	}
	for s, want := range map[string]bool{"0.9.9": false, "1.0.0": true, "1.1.99": true,
		"1.2.0": false, "1.10.0": false} {
		if r.Contains(mustV(t, s)) != want {
			t.Errorf("[1.0.0,1.2.0) contains %s != %v", s, want)
		}
	}
	all, _ := ParseRange(nil, nil)
	if !all.Contains(mustV(t, "0.0.0")) || !all.Contains(mustV(t, "999999999.999999999.999999999")) {
		t.Error("unbounded range")
	}
	upTo, _ := ParseRange(nil, sp("2.0.0"))
	if !upTo.Contains(mustV(t, "0.0.0")) || upTo.Contains(mustV(t, "2.0.0")) {
		t.Error("null introduced")
	}
	from, _ := ParseRange(sp("2.0.0"), nil)
	if from.Contains(mustV(t, "1.99.0")) || !from.Contains(mustV(t, "2.0.0")) {
		t.Error("null fixed")
	}
}

func TestFixByAndWeight(t *testing.T) {
	for sev, days := range map[int]int{100: 7, 90: 7, 89: 30, 70: 30, 69: 90, 40: 90, 39: 180, 0: 180} {
		if got := FixBy(4, sev); got != 4+days {
			t.Errorf("FixBy(4, %d) = %d", sev, got)
		}
	}
	if w := Weight(3, 75, nil, 10, 10); w != 225 {
		t.Errorf("plain weight %d", w)
	}
	if w := Weight(3, 75, nil, 11, 10); w != 1125 {
		t.Errorf("overdue weight %d", w)
	}
	if w := Weight(3, 75, ip(10), 10, 10); w != 2250 {
		t.Errorf("exploited weight %d", w)
	}
	if w := Weight(3, 75, ip(11), 10, 10); w != 225 {
		t.Errorf("exploited later counts early: %d", w)
	}
	if w := Weight(5, 100, ip(0), 50, 7); w != 25000 {
		t.Errorf("both factors %d", w)
	}
}

func TestIDsAndPackages(t *testing.T) {
	for _, s := range []string{"a", "A1_.:-", "x" + string(bytes.Repeat([]byte("y"), 63))} {
		if !ValidID(s) {
			t.Errorf("ValidID(%q)", s)
		}
	}
	for _, s := range []string{"", "a b", "a/b", "é", string(bytes.Repeat([]byte("y"), 65))} {
		if ValidID(s) {
			t.Errorf("ValidID(%q) accepted", s)
		}
	}
	for _, s := range []string{"libz", "0lib", "a-b-", "a"} {
		if !ValidPackage(s) {
			t.Errorf("ValidPackage(%q)", s)
		}
	}
	for _, s := range []string{"", "-a", "Lib", "a_b", "a.b", string(bytes.Repeat([]byte("a"), 65))} {
		if ValidPackage(s) {
			t.Errorf("ValidPackage(%q) accepted", s)
		}
	}
}

// fleet builds a small world: d1 (t1, crit 3, windows 0,3), d2 (t2, crit 1, every day).
func fleet(t *testing.T) *World {
	t.Helper()
	w := New()
	if err := w.Reset([]DeploymentInit{
		{"d2", "t2", 1, []int{0, 1, 2, 3, 4, 5, 6}},
		{"d1", "t1", 3, []int{3, 0}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"1.0.0", "1.1.0", "1.2.0", "1.10.0"} {
		if _, err := w.AddRelease("libz", v, 0); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func adv(id, pkg string, sev, day int, ranges ...[2]*string) Advisory {
	a := Advisory{AdvisoryID: id, Package: pkg, Severity: sev, Likelihood: 10, PublishedDay: day}
	for _, r := range ranges {
		a.Ranges = append(a.Ranges, RangeWire{r[0], r[1]})
	}
	return a
}

func rng(i, f string) [2]*string {
	var a, b *string
	if i != "" {
		a = sp(i)
	}
	if f != "" {
		b = sp(f)
	}
	return [2]*string{a, b}
}

func allExposures(w *World, now int) []Exposure {
	l, _ := w.Exposures(now, "", nil, 1<<30)
	return l
}

func TestResetValidation(t *testing.T) {
	w := fleet(t)
	before, _ := w.Export()
	bad := [][]DeploymentInit{
		{{"d1", "t1", 0, []int{0}}},
		{{"d1", "t1", 6, []int{0}}},
		{{"d1", "t1", 1, []int{}}},
		{{"d1", "t1", 1, []int{7}}},
		{{"d1", "t1", 1, []int{-1}}},
		{{"d1", "t1", 1, []int{1, 1}}},
		{{"d1", "t1", 1, []int{1}}, {"d1", "t1", 1, []int{1}}},
		{{"bad id", "t1", 1, []int{1}}},
	}
	for _, deps := range bad {
		if err := w.Reset(deps); err == nil || err.Code != CodeValidation {
			t.Errorf("Reset(%v) = %v", deps, err)
		}
	}
	if after, _ := w.Export(); !bytes.Equal(before, after) {
		t.Error("a refused reset changed state")
	}
}

func TestReleasesAndAdvisories(t *testing.T) {
	w := fleet(t)
	if _, err := w.AddRelease("libz", "1.0.0", 1); err == nil || err.Code != CodeAlreadyReleased {
		t.Errorf("duplicate release: %v", err)
	}
	if _, err := w.AddRelease("libz", "01.0.0", 1); err == nil || err.Code != CodeValidation {
		t.Errorf("bad version: %v", err)
	}
	if _, err := w.AddRelease("Libz", "1.0.0", 1); err == nil || err.Code != CodeValidation {
		t.Errorf("bad package: %v", err)
	}
	r, err := w.AddRelease("libz", "1.9.0", 2)
	if err != nil || r != (Release{"libz", "1.9.0", 2}) {
		t.Errorf("release %v %v", r, err)
	}
	ok := adv("A1", "libz", 75, 3, rng("1.0.0", "1.2.0"))
	got, err := w.AddAdvisory(ok)
	if err != nil || got.PublishedDay != 3 || got.ExploitedDay != nil || *got.Ranges[0].Fixed != "1.2.0" {
		t.Fatalf("advisory %+v %v", got, err)
	}
	if _, err := w.AddAdvisory(ok); err == nil || err.Code != CodeAlreadyExists {
		t.Errorf("duplicate advisory: %v", err)
	}
	eleven := adv("A2", "libz", 75, 3)
	for i := 0; i < 11; i++ {
		eleven.Ranges = append(eleven.Ranges, RangeWire{nil, nil})
	}
	for _, a := range []Advisory{
		adv("A2", "libz", 75, 3), eleven,
		adv("A2", "libz", 101, 3, rng("", "")), adv("A2", "libz", -1, 3, rng("", "")),
		adv("A2", "libz", 75, 3, rng("1.2.0", "1.0.0")), adv("A2", "libz", 75, 3, rng("1.0", "")),
		adv("A2", "LIBZ", 75, 3, rng("", "")), adv("A 2", "libz", 75, 3, rng("", "")),
		{AdvisoryID: "A2", Package: "libz", Severity: 1, Likelihood: 1001, Ranges: []RangeWire{{}}},
	} {
		if _, err := w.AddAdvisory(a); err == nil || err.Code != CodeValidation {
			t.Errorf("AddAdvisory(%+v) = %v", a, err)
		}
	}
	if _, err := w.AddAdvisory(adv("NOPKG", "unreleased", 0, 3, rng("", ""))); err != nil {
		t.Errorf("advisory for a package without releases: %v", err)
	}
	if _, err := w.MarkExploited("nope", 4); err == nil || err.Code != CodeNotFound {
		t.Errorf("exploit unknown: %v", err)
	}
	x, err := w.MarkExploited("A1", 9)
	if err != nil || x.ExploitedDay == nil || *x.ExploitedDay != 9 {
		t.Errorf("exploit %v %v", x, err)
	}
	if _, err := w.MarkExploited("A1", 10); err == nil || err.Code != CodeAlreadyExploited {
		t.Errorf("exploit twice: %v", err)
	}
	g, _ := w.GetAdvisory("A1")
	if *g.ExploitedDay != 9 {
		t.Error("exploited day not kept")
	}
}

func TestScanValidationLeavesStateUnchanged(t *testing.T) {
	w := fleet(t)
	if _, err := w.ApplyScan("d1", 1, []PkgVer{{"libz", "1.0.0"}}); err != nil {
		t.Fatal(err)
	}
	before, _ := w.Export()
	cases := []struct {
		pkgs []PkgVer
		code string
	}{
		{[]PkgVer{{"libz", "1.1.0"}, {"libz", "1.2.0"}}, CodeValidation},
		{[]PkgVer{{"libz", "9.9.9"}, {"libz", "9.9.9"}}, CodeValidation}, // validation before state
		{[]PkgVer{{"libz", "1.0"}}, CodeValidation},
		{[]PkgVer{{"Libz", "1.0.0"}}, CodeValidation},
		{[]PkgVer{{"libz", "1.3.0"}}, CodeUnknownRelease},
		{[]PkgVer{{"other", "1.0.0"}}, CodeUnknownRelease},
	}
	for _, c := range cases {
		if _, err := w.ApplyScan("d1", 2, c.pkgs); err == nil || err.Code != c.code {
			t.Errorf("scan %v = %v, want %s", c.pkgs, err, c.code)
		}
	}
	if _, err := w.ApplyScan("nope", 2, nil); err == nil || err.Code != CodeNotFound {
		t.Errorf("scan unknown deployment: %v", err)
	}
	if after, _ := w.Export(); !bytes.Equal(before, after) {
		t.Error("a refused scan changed state")
	}
	d, err := w.ApplyScan("d1", 2, []PkgVer{})
	if err != nil || len(d.Packages) != 0 || *d.LastScanDay != 2 {
		t.Errorf("empty scan %+v %v", d, err)
	}
}

func TestDeploymentRecordAndChanges(t *testing.T) {
	w := fleet(t)
	d, _ := w.GetDeployment("d1")
	if d.LastScanDay != nil || len(d.Packages) != 0 || !reflect.DeepEqual(d.Windows, []int{3, 0}) {
		t.Errorf("fresh record %+v", d)
	}
	w.AddRelease("abc", "0.1.0", 0)
	d, _ = w.ApplyScan("d1", 4, []PkgVer{{"libz", "1.0.0"}, {"abc", "0.1.0"}})
	if d.Packages[0].Package != "abc" || *d.LastScanDay != 4 {
		t.Errorf("packages not in package order: %+v", d)
	}
	for _, c := range []struct {
		crit *int
		win  []int
	}{{nil, nil}, {ip(0), nil}, {ip(6), nil}, {nil, []int{}}, {nil, []int{7}}, {nil, []int{2, 2}}, {ip(3), []int{9}}} {
		if _, err := w.ApplyChange("d1", 5, c.crit, c.win); err == nil || err.Code != CodeValidation {
			t.Errorf("change %v %v = %v", c.crit, c.win, err)
		}
	}
	d, _ = w.GetDeployment("d1")
	if d.Criticality != 3 || !reflect.DeepEqual(d.Windows, []int{3, 0}) {
		t.Error("a refused change changed state")
	}
	d, err := w.ApplyChange("d1", 5, ip(5), nil)
	if err != nil || d.Criticality != 5 || !reflect.DeepEqual(d.Windows, []int{3, 0}) {
		t.Errorf("criticality change %+v %v", d, err)
	}
	d, _ = w.ApplyChange("d1", 5, nil, []int{1, 4})
	if d.Criticality != 5 || !reflect.DeepEqual(d.Windows, []int{1, 4}) {
		t.Errorf("windows change %+v", d)
	}
	if _, err := w.ApplyChange("nope", 5, ip(1), nil); err == nil || err.Code != CodeNotFound {
		t.Error("change unknown deployment")
	}
}

func TestExposureLifecycle(t *testing.T) {
	w := fleet(t)
	w.ApplyScan("d1", 1, []PkgVer{{"libz", "1.0.0"}})
	// publication opens on the published day
	w.AddAdvisory(adv("A1", "libz", 75, 3, rng("1.0.0", "1.2.0")))
	l := allExposures(w, 3)
	want := Exposure{"d1", "A1", "libz", "1.0.0", 3, 33, false, false}
	if len(l) != 1 || l[0] != want {
		t.Fatalf("after publication %+v", l)
	}
	// a scan that moves inside the range keeps the exposure, with the new version
	w.ApplyScan("d1", 4, []PkgVer{{"libz", "1.1.0"}})
	l = allExposures(w, 4)
	if len(l) != 1 || l[0].OpenedDay != 3 || l[0].Version != "1.1.0" || l[0].FixBy != 33 {
		t.Fatalf("moved inside %+v", l)
	}
	// a change does not move the fix-by day
	w.ApplyChange("d1", 5, ip(1), nil)
	if l = allExposures(w, 5); l[0].FixBy != 33 {
		t.Fatal("change moved fix_by")
	}
	// overdue only when the day is past fix_by; exploited once flagged
	if l = allExposures(w, 33); l[0].Overdue {
		t.Error("overdue on the fix-by day")
	}
	w.MarkExploited("A1", 34)
	if l = allExposures(w, 34); !l[0].Overdue || !l[0].Exploited {
		t.Errorf("overdue/exploited %+v", l)
	}
	s := w.Summary(34)
	if s != (Summary{34, 1, 1, 1, 1 * 75 * 10 * 5}) {
		t.Errorf("summary %+v", s)
	}
	// upgrade out closes; going back opens a new exposure
	w.ApplyScan("d1", 40, []PkgVer{{"libz", "1.2.0"}})
	if l = allExposures(w, 40); len(l) != 0 {
		t.Fatalf("not closed %+v", l)
	}
	w.ApplyScan("d1", 41, []PkgVer{{"libz", "1.0.0"}})
	l = allExposures(w, 41)
	if len(l) != 1 || l[0].OpenedDay != 41 || l[0].FixBy != 71 {
		t.Fatalf("reopen %+v", l)
	}
	// removing the package closes too
	w.ApplyScan("d1", 42, nil)
	if s = w.Summary(42); s.OpenExposures != 0 || s.Risk != 0 {
		t.Errorf("summary after removal %+v", s)
	}
}

func TestMultipleRangesAndPackages(t *testing.T) {
	w := fleet(t)
	w.AddRelease("abc", "2.0.0", 0)
	w.ApplyScan("d2", 1, []PkgVer{{"libz", "1.10.0"}, {"abc", "2.0.0"}})
	w.AddAdvisory(adv("B", "libz", 95, 2, rng("1.0.0", "1.1.0"), rng("1.9.0", "")))
	w.AddAdvisory(adv("A", "abc", 10, 2, rng("", "")))
	w.AddAdvisory(adv("C", "libz", 50, 2, rng("1.0.0", "1.2.0")))
	l := allExposures(w, 2)
	if len(l) != 2 || l[0].AdvisoryID != "A" || l[1].AdvisoryID != "B" || l[1].FixBy != 9 || l[0].FixBy != 182 {
		t.Fatalf("exposures %+v", l)
	}
}

func TestPagingOrderAndTeams(t *testing.T) {
	w := New()
	ids := []string{"d2", "d10", "D1", "d1"}
	var inits []DeploymentInit
	for i, id := range ids {
		inits = append(inits, DeploymentInit{id, fmt.Sprintf("t%d", i%2), 1, []int{0}})
	}
	w.Reset(inits)
	w.AddRelease("p", "1.0.0", 0)
	for _, id := range ids {
		w.ApplyScan(id, 0, []PkgVer{{"p", "1.0.0"}})
	}
	for _, a := range []string{"b", "a", "B"} {
		w.AddAdvisory(adv(a, "p", 50, 0, rng("", "")))
	}
	var keys []string
	for _, e := range allExposures(w, 0) {
		keys = append(keys, e.DeploymentID+"/"+e.AdvisoryID)
	}
	want := []string{"D1/B", "D1/a", "D1/b", "d1/B", "d1/a", "d1/b", "d10/B", "d10/a", "d10/b",
		"d2/B", "d2/a", "d2/b"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("order %v", keys)
	}
	// page through 5 at a time
	var paged []string
	var after *[2]string
	for {
		page, more := w.Exposures(0, "", after, 5)
		for _, e := range page {
			paged = append(paged, e.DeploymentID+"/"+e.AdvisoryID)
		}
		if !more {
			break
		}
		last := page[len(page)-1]
		after = &[2]string{last.DeploymentID, last.AdvisoryID}
	}
	if !reflect.DeepEqual(paged, want) {
		t.Errorf("paged %v", paged)
	}
	// exact fit: has_more false
	if page, more := w.Exposures(0, "", nil, 12); len(page) != 12 || more {
		t.Errorf("exact page %d %v", len(page), more)
	}
	// after a key that is not present, and after a deployment with nothing after it
	page, _ := w.Exposures(0, "", &[2]string{"d1", "Z"}, 100)
	if page[0].DeploymentID+"/"+page[0].AdvisoryID != "d1/a" {
		t.Errorf("after absent key %v", page[0])
	}
	if page, more := w.Exposures(0, "", &[2]string{"d2", "b"}, 100); len(page) != 0 || more {
		t.Error("after the last")
	}
	// deployment filter and team scoping
	page, _ = w.Exposures(0, "d10", nil, 100)
	if len(page) != 3 || page[0].DeploymentID != "d10" {
		t.Errorf("filter %v", page)
	}
	page, _ = w.ExposuresFor(0, "t0", "", nil, 100) // d2 and D1
	if len(page) != 6 || page[0].DeploymentID != "D1" || page[5].DeploymentID != "d2" {
		t.Errorf("team %v", page)
	}
	if page, _ = w.ExposuresFor(0, "t0", "d1", nil, 100); len(page) != 0 {
		t.Error("team sees another team's deployment")
	}
	if team, ok := w.TeamOf("d10"); !ok || team != "t1" {
		t.Error("TeamOf")
	}
}

// checkRules holds a plan to rules 3 and 4 of spec §1 against w's state.
func checkRules(t *testing.T, w *World, p Plan, slots int) {
	t.Helper()
	if p.Upgrades == nil || len(p.Upgrades) > slots {
		t.Fatalf("plan size %d of %d", len(p.Upgrades), slots)
	}
	done := map[[2]string]bool{}
	for _, u := range p.Upgrades {
		d := w.deps[u.DeploymentID]
		if d == nil || !inWindow(d.winMask, p.Day) {
			t.Fatalf("%v outside windows", u)
		}
		cur, runs := d.pkgs[u.Package]
		v, ok := ParseVersion(u.Version)
		if !runs || !ok || !w.pkgs[u.Package].released(v) || Compare(v, cur) <= 0 {
			t.Fatalf("%v is not a released newer version", u)
		}
		k := [2]string{u.DeploymentID, u.Package}
		if done[k] {
			t.Fatalf("%v twice", u)
		}
		done[k] = true
	}
	if len(p.Upgrades) == slots {
		return
	}
	for _, d := range w.deps {
		if !inWindow(d.winMask, p.Day) {
			continue
		}
		for _, e := range d.open {
			if done[[2]string{d.id, e.pkg}] {
				continue
			}
			pk := w.pkgs[e.pkg]
			for i := pk.newerFrom(e.version); i < len(pk.versions); i++ {
				if !e.adv.covers(pk.versions[i]) {
					t.Fatalf("rule 4: %d of %d slots while %s %s -> %s closes %s", len(p.Upgrades),
						slots, d.id, e.pkg, pk.versions[i], e.adv.id)
				}
			}
		}
	}
}

func TestPlanRulesSmall(t *testing.T) {
	w := fleet(t)
	w.ApplyScan("d1", 0, []PkgVer{{"libz", "1.0.0"}})
	w.ApplyScan("d2", 0, []PkgVer{{"libz", "1.0.0"}})
	w.AddAdvisory(adv("A1", "libz", 75, 0, rng("1.0.0", "1.2.0")))
	w.AddAdvisory(adv("A2", "libz", 95, 0, rng("1.0.0", "1.10.0")))
	// day 1: only d2 is in its windows
	p, err := w.Plan(1, 5)
	if err != nil {
		t.Fatal(err)
	}
	checkRules(t, w, p, 5)
	if len(p.Upgrades) != 1 || p.Upgrades[0] != (Upgrade{"d2", "libz", "1.10.0"}) {
		t.Errorf("plan %+v", p)
	}
	if _, err := w.Plan(1, 5); err == nil || err.Code != CodeAlreadyPlanned {
		t.Errorf("second plan for a day: %v", err)
	}
	// a plan changes nothing a deployment runs
	if d, _ := w.GetDeployment("d2"); d.Packages[0].Version != "1.0.0" {
		t.Error("plan changed what runs")
	}
	// day 3: both in windows, one slot: the higher criticality deployment
	p, _ = w.Plan(3, 1)
	checkRules(t, w, p, 1)
	if len(p.Upgrades) != 1 || p.Upgrades[0].DeploymentID != "d1" {
		t.Errorf("plan %+v", p)
	}
	p, _ = w.Plan(7, 0)
	if p.Upgrades == nil || len(p.Upgrades) != 0 {
		t.Error("zero-slot plan")
	}
	if _, err := w.Plan(8, 1001); err == nil || err.Code != CodeValidation {
		t.Error("slots > 1000")
	}
	if got, ok := w.GetPlan(3); !ok || got.Upgrades[0].DeploymentID != "d1" {
		t.Error("GetPlan")
	}
	b := w.BaselinePlan(3, 1)
	checkRules(t, w, b, 1)
	// the starting policy goes to the oldest closing version of the heaviest exposure
	if len(b.Upgrades) != 1 || b.Upgrades[0] != (Upgrade{"d1", "libz", "1.10.0"}) {
		t.Errorf("baseline %+v", b)
	}
}

func TestPlanAvoidsOpeningExposures(t *testing.T) {
	w := fleet(t)
	w.ApplyScan("d2", 0, []PkgVer{{"libz", "1.0.0"}})
	w.AddAdvisory(adv("OLD", "libz", 50, 0, rng("1.0.0", "1.1.0")))
	w.AddAdvisory(adv("NEW", "libz", 99, 0, rng("1.2.0", "")))
	p, _ := w.Plan(1, 3)
	if len(p.Upgrades) != 1 || p.Upgrades[0].Version != "1.1.0" {
		t.Errorf("plan %+v", p)
	}
}

// randomWorld builds a seeded world with rng-driven fleet, releases, advisories and scans.
func randomWorld(seed int64, deps, pkgs, advs, perDep, versions int) *World {
	r := rand.New(rand.NewSource(seed))
	w := New()
	var inits []DeploymentInit
	for i := 0; i < deps; i++ {
		var win []int
		for d := 0; d < 7; d++ {
			if r.Intn(3) == 0 {
				win = append(win, d)
			}
		}
		if len(win) == 0 {
			win = []int{r.Intn(7)}
		}
		inits = append(inits, DeploymentInit{fmt.Sprintf("d%03d", i), fmt.Sprintf("t%d", i%20), 1 + r.Intn(5), win})
	}
	w.Reset(inits)
	vers := map[string][]string{}
	for p := 0; p < pkgs; p++ {
		name := fmt.Sprintf("lib%03d", p)
		major, minor, patch := 1, 0, 0
		for v := 0; v < versions; v++ {
			s := fmt.Sprintf("%d.%d.%d", major, minor, patch)
			w.AddRelease(name, s, 0)
			vers[name] = append(vers[name], s)
			switch r.Intn(10) {
			case 0:
				major, minor, patch = major+1, 0, 0
			case 1, 2:
				minor, patch = minor+1, 0
			default:
				patch++
			}
		}
	}
	for i := 0; i < deps; i++ {
		var pv []PkgVer
		seen := map[string]bool{}
		for len(pv) < perDep {
			name := fmt.Sprintf("lib%03d", int(float64(pkgs)*r.Float64()*r.Float64()))
			if seen[name] {
				continue
			}
			seen[name] = true
			vs := vers[name]
			pv = append(pv, PkgVer{name, vs[r.Intn(len(vs))]})
		}
		w.ApplyScan(fmt.Sprintf("d%03d", i), 0, pv)
	}
	for a := 0; a < advs; a++ {
		name := fmt.Sprintf("lib%03d", int(float64(pkgs)*r.Float64()*r.Float64()))
		vs := vers[name]
		lo := r.Intn(len(vs) - 1)
		hi := lo + 1 + r.Intn(len(vs)-lo-1)
		ranges := []RangeWire{{sp(vs[lo]), sp(vs[hi])}}
		if r.Intn(10) == 0 {
			ranges = append(ranges, RangeWire{sp(vs[hi]), nil})
		}
		w.AddAdvisory(Advisory{AdvisoryID: fmt.Sprintf("ADV-%04d", a), Package: name, Ranges: ranges,
			Severity: r.Intn(101), Likelihood: r.Intn(1001), PublishedDay: 0})
		if r.Intn(8) == 0 {
			w.MarkExploited(fmt.Sprintf("ADV-%04d", a), r.Intn(5))
		}
	}
	return w
}

func TestPlanRulesRandom(t *testing.T) {
	for seed := int64(1); seed <= 30; seed++ {
		w := randomWorld(seed, 60, 20, 80, 8, 12)
		for day := 5; day < 12; day++ {
			slots := []int{0, 1, 5, 40, 1000}[int(seed+int64(day))%5]
			checkRules(t, w, w.BaselinePlan(day, slots), slots)
			p, err := w.Plan(day, slots)
			if err != nil {
				t.Fatal(err)
			}
			checkRules(t, w, p, slots)
		}
	}
}

func TestPlanDeterministicAndSnapshotRoundTrip(t *testing.T) {
	a := randomWorld(7, 80, 30, 120, 10, 15)
	b := randomWorld(7, 80, 30, 120, 10, 15)
	doc, err := a.Export()
	if err != nil {
		t.Fatal(err)
	}
	c := New()
	if err := c.Import(doc); err != nil {
		t.Fatal(err)
	}
	again, _ := c.Export()
	if !bytes.Equal(doc, again) {
		t.Fatal("export -> import -> export differs")
	}
	for day := 5; day < 10; day++ {
		pa, _ := a.Plan(day, 30)
		pb, _ := b.Plan(day, 30)
		pc, _ := c.Plan(day, 30)
		if !reflect.DeepEqual(pa, pb) || !reflect.DeepEqual(pa, pc) {
			t.Fatalf("day %d plans differ", day)
		}
	}
	if !reflect.DeepEqual(allExposures(a, 10), allExposures(c, 10)) || a.Summary(10) != c.Summary(10) {
		t.Fatal("imported world differs")
	}
	// plans travel too
	doc, _ = a.Export()
	d := New()
	d.Import(doc)
	if _, err := d.Plan(6, 3); err == nil || err.Code != CodeAlreadyPlanned {
		t.Error("imported plans forgotten")
	}
}

func TestImportRejects(t *testing.T) {
	w := fleet(t)
	w.ApplyScan("d1", 1, []PkgVer{{"libz", "1.0.0"}})
	w.AddAdvisory(adv("A1", "libz", 75, 3, rng("1.0.0", "1.2.0")))
	good, _ := w.Export()
	bad := []string{
		``, `{}`, `[]`, `null`, `{"format":"exposure-engine/1"}`,
		string(good) + ` {}`,
		string(bytes.Replace(good, []byte(`"format":"exposure-engine/1"`), []byte(`"format":"x"`), 1)),
		string(bytes.Replace(good, []byte(`"format"`), []byte(`"extra":1,"format"`), 1)),
		string(bytes.Replace(good, []byte(`"opened_day":3`), []byte(`"opened_day":4`), 1)),
		string(bytes.Replace(good, []byte(`"exposures":[{`), []byte(`"exposures":[],"x":[{`), 1)),
		string(bytes.Replace(good, []byte(`"version":"1.0.0","day":0`), []byte(`"version":"1.0","day":0`), 1)),
		string(bytes.Replace(good, []byte(`"criticality":3`), []byte(`"criticality":9`), 1)),
	}
	target := fleet(t)
	before, _ := target.Export()
	for i, doc := range bad {
		if err := target.Import([]byte(doc)); err == nil || err.Code != CodeValidation {
			t.Errorf("bad doc %d imported: %v", i, err)
		}
	}
	if after, _ := target.Export(); !bytes.Equal(before, after) {
		t.Error("a refused import changed state")
	}
	if err := target.Import(good); err != nil {
		t.Errorf("good doc: %v", err)
	}
}

// TestPlanLatencyAtMaxScale: spec §2 maxima, with everything in its window and 1000 slots,
// and the advisories piled onto a few packages every deployment runs.
func TestPlanLatencyAtMaxScale(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	w := New()
	var inits []DeploymentInit
	for i := 0; i < 300; i++ {
		inits = append(inits, DeploymentInit{fmt.Sprintf("d%03d", i), "t1", 1 + i%5, []int{0, 1, 2, 3, 4, 5, 6}})
	}
	w.Reset(inits)
	for p := 0; p < 100; p++ {
		for v := 0; v < 30; v++ {
			w.AddRelease(fmt.Sprintf("lib%03d", p), fmt.Sprintf("1.%d.0", v), 0)
		}
	}
	for i := 0; i < 300; i++ {
		var pv []PkgVer // everyone runs lib000-lib029, so every advisory reaches every deployment
		for p := 0; p < 30; p++ {
			pv = append(pv, PkgVer{fmt.Sprintf("lib%03d", p), fmt.Sprintf("1.%d.0", (i+p)%25)})
		}
		w.ApplyScan(fmt.Sprintf("d%03d", i), 0, pv)
	}
	for a := 0; a < 600; a++ {
		lo := a % 24
		w.AddAdvisory(Advisory{AdvisoryID: fmt.Sprintf("A%03d", a), Package: fmt.Sprintf("lib%03d", a%4),
			Ranges:   []RangeWire{{sp(fmt.Sprintf("1.%d.0", lo)), sp(fmt.Sprintf("1.%d.0", lo+1+a%5))}},
			Severity: a % 101, Likelihood: a % 1001, PublishedDay: 0})
	}
	var worst time.Duration
	for day := 1; day <= 7; day++ {
		start := time.Now()
		p, err := w.Plan(day, 1000)
		el := time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		checkRules(t, w, p, 1000)
		if el > worst {
			worst = el
		}
	}
	t.Logf("worst Plan at max scale: %v", worst)
	if worst > 250*time.Millisecond {
		t.Errorf("Plan took %v", worst)
	}
}

func BenchmarkPlanMaxScale(b *testing.B) {
	w := randomWorld(3, 300, 100, 600, 30, 30)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w.Propose(i%7, 1000, DefaultOptions)
	}
}
