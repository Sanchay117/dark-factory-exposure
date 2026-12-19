package engine

import (
	"bytes"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"
)

func sp(s string) *string { return &s }
func ip(i int) *int       { return &i }

func TestFixByAndWeight(t *testing.T) {
	for sev, days := range map[int]int{100: 7, 90: 7, 89: 30, 70: 30, 69: 90, 40: 90, 39: 180, 0: 180} {
		if got := FixBy(4, sev); got != 4+days {
			t.Errorf("FixBy(4, %d) = %d", sev, got)
		}
	}
	if Weight(3, 75, nil, 10, 10) != 225 || Weight(3, 75, nil, 11, 10) != 1125 ||
		Weight(3, 75, ip(10), 10, 10) != 2250 || Weight(3, 75, ip(11), 10, 10) != 225 ||
		Weight(5, 100, ip(0), 50, 7) != 25000 {
		t.Error("weight arithmetic")
	}
}

// fleet: d1 (t1, crit 3, windows 3,0), d2 (t2, crit 1, every day); heron libz 1.9, 2.0, 2.1;
// crane libz 1.0-1, 2.0-1; plain libz 1.0.0, 1.1.0.
func fleet(t *testing.T) *World {
	t.Helper()
	w := New()
	if err := w.Reset([]DeploymentInit{
		{"d2", "t2", 1, []int{0, 1, 2, 3, 4, 5, 6}},
		{"d1", "t1", 3, []int{3, 0}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, r := range [][2]string{{Heron, "1.9"}, {Heron, "2.0"}, {Heron, "2.1"}, {Crane, "1.0-1"},
		{Crane, "2.0-1"}, {Plain, "1.0.0"}, {Plain, "1.1.0"}} {
		if _, err := w.AddRelease(r[0], "libz", r[1], 0, nil); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func adv(id, eco string, sev, day int, ranges ...[2]*string) Advisory {
	a := Advisory{AdvisoryID: id, Ecosystem: eco, Package: "libz", Severity: sev, Likelihood: 10, PublishedDay: day}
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

func all(w *World, now int, eco string) []Exposure {
	l, _, _ := w.Exposures(now, nil, "", eco, nil, 1<<30)
	return l
}

func snapshot(w *World) []byte {
	b, err := w.Export()
	if err != nil {
		panic(err)
	}
	return b
}

func TestSameVersionReleases(t *testing.T) {
	w := fleet(t)
	for _, c := range [][2]string{{Heron, "2.0.0"}, {Heron, "0!2"}, {Crane, "0:1.00-1"}, {Plain, "1.0.0"}} {
		if _, err := w.AddRelease(c[0], "libz", c[1], 1, nil); err == nil || err.Code != CodeAlreadyReleased {
			t.Errorf("%s %s: %v", c[0], c[1], err)
		}
	}
	// the same name in another ecosystem is another package
	if _, err := w.AddRelease(Wren, "libz", "1.0.0", 1, nil); err != nil {
		t.Errorf("wren libz: %v", err)
	}
	before := snapshot(w)
	for _, c := range [][3]string{{"npm", "libz", "1.0.0"}, {"", "libz", "1.0.0"}, {Heron, "libz", "2.0.rc1"},
		{Crane, "Libz", "1.0"}, {Wren, "libz", "1.0"}, {Heron, "libz", strings.Repeat("1.", 32) + "0"}} {
		if _, err := w.AddRelease(c[0], c[1], c[2], 1, nil); err == nil || err.Code != CodeValidation {
			t.Errorf("AddRelease(%v) = %v", c, err)
		}
	}
	if !bytes.Equal(before, snapshot(w)) {
		t.Error("a refused release changed state")
	}
}

func TestYanks(t *testing.T) {
	w := fleet(t)
	y, err := w.AddYank(Heron, "libz", "2.0.0", 9)
	if err != nil || y != (Yank{Heron, "libz", "2.0", 9}) {
		t.Fatalf("yank by an equivalent text: %+v %v", y, err)
	}
	if _, err := w.AddYank(Heron, "libz", "0!2", 9); err == nil || err.Code != CodeAlreadyYanked {
		t.Errorf("second yank: %v", err)
	}
	if _, err := w.AddYank(Heron, "libz", "2.2", 9); err == nil || err.Code != CodeUnknownRelease {
		t.Errorf("unreleased: %v", err)
	}
	if _, err := w.AddYank(Wren, "libz", "2.0.0", 9); err == nil || err.Code != CodeUnknownRelease {
		t.Errorf("other ecosystem: %v", err)
	}
	if _, err := w.AddYank(Heron, "libz", "2.0-1", 9); err == nil || err.Code != CodeValidation {
		t.Errorf("bad text: %v", err)
	}
	// a scan may still report a yanked release
	if _, err := w.ApplyScan("d2", 9, []PkgVer{{Heron, "libz", "2.0"}}); err != nil {
		t.Errorf("scan of a yanked release: %v", err)
	}
}

func TestScansExposuresAndIdentity(t *testing.T) {
	w := fleet(t)
	d, err := w.ApplyScan("d2", 1, []PkgVer{{Plain, "libz", "1.0.0"}, {Heron, "libz", "1.9.0"}, {Crane, "libz", "0:1.0-1"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []PkgVer{{Crane, "libz", "0:1.0-1"}, {Heron, "libz", "1.9.0"}, {Plain, "libz", "1.0.0"}}
	if !reflect.DeepEqual(d.Packages, want) {
		t.Errorf("packages %+v", d.Packages)
	}
	w.AddAdvisory(adv("H", Heron, 95, 2, rng("1.0", "2.0")))
	w.AddAdvisory(adv("C", Crane, 50, 2, rng("", "2.0-1")))
	w.AddAdvisory(adv("W", Wren, 50, 2, rng("", ""))) // d2 runs no wren libz
	l := all(w, 2, "")
	if len(l) != 2 || !reflect.DeepEqual(l[0], Exposure{"d2", "C", Crane, "libz", "0:1.0-1", []string{"libz"}, 2, 92, false, false}) ||
		!reflect.DeepEqual(l[1], Exposure{"d2", "H", Heron, "libz", "1.9.0", []string{"libz"}, 2, 9, false, false}) {
		t.Fatalf("exposures %+v", l)
	}
	if l = all(w, 2, Heron); len(l) != 1 || l[0].AdvisoryID != "H" {
		t.Errorf("ecosystem filter %+v", l)
	}
	if l = all(w, 2, Wren); len(l) != 0 {
		t.Errorf("wren filter %+v", l)
	}
	// rescanning the same version written another way keeps the exposure, with the new text
	w.ApplyScan("d2", 3, []PkgVer{{Heron, "libz", "1.9"}, {Crane, "libz", "1.0-1"}})
	l = all(w, 3, Heron)
	if len(l) != 1 || l[0].Version != "1.9" || l[0].OpenedDay != 2 {
		t.Errorf("rescan %+v", l)
	}
	// moving to 2.0.0 (released as 2.0) closes H
	w.ApplyScan("d2", 4, []PkgVer{{Heron, "libz", "2.0.0"}})
	if l = all(w, 4, ""); len(l) != 0 {
		t.Errorf("after upgrade %+v", l)
	}
	before := snapshot(w)
	for _, c := range []struct {
		pkgs []PkgVer
		code string
	}{
		{[]PkgVer{{Heron, "libz", "2.0"}, {Heron, "libz", "2.1"}}, CodeValidation},
		{[]PkgVer{{Heron, "libz", "9.9"}, {Heron, "libz", "9.9"}}, CodeValidation},
		{[]PkgVer{{"npm", "libz", "1.0.0"}}, CodeValidation},
		{[]PkgVer{{Heron, "libz", "2.0-1"}}, CodeValidation},
		{[]PkgVer{{Heron, "libz", "2.2"}}, CodeUnknownRelease},
		{[]PkgVer{{Wren, "libz", "1.0.0"}}, CodeUnknownRelease},
	} {
		if _, err := w.ApplyScan("d2", 5, c.pkgs); err == nil || err.Code != c.code {
			t.Errorf("scan %v = %v, want %s", c.pkgs, err, c.code)
		}
	}
	if !bytes.Equal(before, snapshot(w)) {
		t.Error("a refused scan changed state")
	}
	// plain and heron libz with the same text are two packages
	if _, err := w.ApplyScan("d1", 5, []PkgVer{{Plain, "libz", "1.0.0"}, {Wren, "libz", "1.0.0"}}); err == nil {
		t.Error("wren libz 1.0.0 is not released")
	}
}

func TestAdvisoryValidation(t *testing.T) {
	w := fleet(t)
	before := snapshot(w)
	eleven := adv("A", Heron, 50, 1)
	for i := 0; i < 11; i++ {
		eleven.Ranges = append(eleven.Ranges, RangeWire{})
	}
	for _, a := range []Advisory{
		adv("A", "npm", 50, 1, rng("", "")), adv("A", "", 50, 1, rng("", "")), eleven, adv("A", Heron, 50, 1),
		adv("A", Heron, 50, 1, rng("2.0", "2.0.0")), adv("A", Heron, 50, 1, rng("2.0-1", "")),
		adv("A", Crane, 101, 1, rng("", "")), adv("A B", Crane, 1, 1, rng("", "")),
	} {
		if _, err := w.AddAdvisory(a); err == nil || err.Code != CodeValidation {
			t.Errorf("AddAdvisory(%+v) = %v", a, err)
		}
	}
	if !bytes.Equal(before, snapshot(w)) {
		t.Error("a refused advisory changed state")
	}
	got, err := w.AddAdvisory(adv("A", Heron, 50, 1, rng("2.0.0", "2.1.0")))
	if err != nil || *got.Ranges[0].Introduced != "2.0.0" || got.Ecosystem != Heron {
		t.Errorf("ranges as published %+v %v", got, err)
	}
}

func TestFreezes(t *testing.T) {
	w := fleet(t)
	for _, c := range [][3]int{{9, 15, 10}, {12, 11, 10}, {-1, 1, -1}} {
		if _, err := w.AddFreeze("d1", c[0], c[1], c[2]); err == nil || err.Code != CodeValidation {
			t.Errorf("freeze %v: %v", c, err)
		}
	}
	if _, err := w.AddFreeze("nope", 10, 10, 10); err == nil || err.Code != CodeNotFound {
		t.Errorf("unknown deployment: %v", err)
	}
	f, err := w.AddFreeze("d2", 12, 15, 10)
	if err != nil || f != (Freeze{"d2", 12, 15, 10}) {
		t.Fatalf("freeze %+v %v", f, err)
	}
	w.ApplyScan("d2", 10, []PkgVer{{Plain, "libz", "1.0.0"}})
	w.AddAdvisory(Advisory{AdvisoryID: "P", Ecosystem: Plain, Package: "libz", Severity: 50,
		Ranges: []RangeWire{{nil, sp("1.1.0")}}, PublishedDay: 10})
	for day, want := range map[int]int{11: 1, 12: 0, 15: 0, 16: 1} {
		p := w.Propose(day, 5, DefaultOptions)
		if len(p.Upgrades) != want {
			t.Errorf("day %d: %+v", day, p)
		}
		if b := w.BaselinePlan(day, 5); len(b.Upgrades) != want {
			t.Errorf("baseline day %d: %+v", day, b)
		}
	}
}

func TestSlotsTaken(t *testing.T) {
	ups := []Upgrade{
		{"d1", Heron, "libz", "2.0"}, {"d2", Heron, "libz", "2.0.0"}, {"d3", Heron, "libz", "0!2"},
		{"d4", Heron, "libz", "2.1"}, {"d5", Crane, "libz", "2.0-1"}, {"d6", Plain, "libz", "1.1.0"},
		{"d7", Plain, "libz", "1.1.0"}, {"d8", Heron, "other", "2.0"},
	}
	if got := SlotsTaken(ups); got != 6 {
		t.Errorf("SlotsTaken = %d", got)
	}
}

func TestPlanSharingAndYanks(t *testing.T) {
	w := fleet(t)
	for _, id := range []string{"d1", "d2"} {
		w.ApplyScan(id, 0, []PkgVer{{Heron, "libz", "1.9"}, {Plain, "libz", "1.0.0"}})
	}
	w.AddAdvisory(adv("H", Heron, 95, 0, rng("", "2.0")))
	w.AddAdvisory(Advisory{AdvisoryID: "P", Ecosystem: Plain, Package: "libz", Severity: 60,
		Ranges: []RangeWire{{nil, sp("1.1.0")}}, PublishedDay: 0})
	// day 0: both deployments are open; one slot moves both to the same heron release
	p, err := w.Plan(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	checkRules(t, w, p, 1)
	if len(p.Upgrades) != 2 || p.Upgrades[0].Ecosystem != Heron || p.Upgrades[1].Ecosystem != Heron ||
		p.Upgrades[0].Version != p.Upgrades[1].Version {
		t.Errorf("shared plan %+v", p)
	}
	// yanked releases are never targets
	w.AddYank(Heron, "libz", "2.1", 1)
	w.AddYank(Heron, "libz", "2.0", 1)
	p, _ = w.Plan(1, 5)
	checkRules(t, w, p, 5)
	for _, u := range p.Upgrades {
		if u.Ecosystem == Heron {
			t.Errorf("upgrade to a yanked release %+v", u)
		}
	}
	b := w.BaselinePlan(2, 5)
	checkRules(t, w, b, 5)
	if _, err := w.Plan(1, 5); err == nil || err.Code != CodeAlreadyPlanned {
		t.Error("already_planned")
	}
}

func TestBaselineSharesAndWalksOn(t *testing.T) {
	w := New()
	w.Reset([]DeploymentInit{{"a", "t", 5, []int{0}}, {"b", "t", 1, []int{0}}, {"c", "t", 1, []int{0}}})
	for _, v := range []string{"1.0", "1.1", "1.2"} {
		w.AddRelease(Heron, "h", v, 0, nil)
	}
	w.AddRelease(Plain, "p", "1.0.0", 0, nil)
	w.AddRelease(Plain, "p", "2.0.0", 0, nil)
	w.ApplyScan("a", 0, []PkgVer{{Plain, "p", "1.0.0"}})
	w.ApplyScan("b", 0, []PkgVer{{Heron, "h", "1.0"}})
	w.ApplyScan("c", 0, []PkgVer{{Heron, "h", "1.0"}})
	w.AddAdvisory(Advisory{AdvisoryID: "1", Ecosystem: Plain, Package: "p", Severity: 90, Ranges: []RangeWire{{nil, sp("2.0.0")}}})
	w.AddAdvisory(Advisory{AdvisoryID: "2", Ecosystem: Heron, Package: "h", Severity: 50, Ranges: []RangeWire{{nil, sp("1.1")}}})
	// one slot: the heaviest (plain on a) takes it; heron on b and c cannot fit and is passed over
	p := w.BaselinePlan(0, 1)
	if len(p.Upgrades) != 1 || p.Upgrades[0].DeploymentID != "a" {
		t.Errorf("baseline %+v", p)
	}
	// two slots: plain on a, then heron 1.1 on b and c share the second
	p = w.BaselinePlan(0, 2)
	if len(p.Upgrades) != 3 || p.Upgrades[1].Version != "1.1" || p.Upgrades[2].Version != "1.1" {
		t.Errorf("baseline %+v", p)
	}
}

// checkRules holds a plan to rules 3 and 4 of spec §1 as stage 2 counts slots.
func checkRules(t *testing.T, w *World, p Plan, slots int) {
	t.Helper()
	if p.Upgrades == nil {
		t.Fatal("nil upgrades")
	}
	taken := SlotsTaken(p.Upgrades)
	if taken > slots {
		t.Fatalf("plan takes %d of %d slots", taken, slots)
	}
	done := map[string]bool{}
	for _, u := range p.Upgrades {
		d := w.deps[u.DeploymentID]
		k := pkgKey{u.Ecosystem, u.Package}
		if d == nil || !d.available(p.Day) {
			t.Fatalf("%v outside windows or frozen", u)
		}
		cur, runs := d.pkgs[k]
		v, ok := ParseVersion(u.Ecosystem, u.Version)
		if !runs || !ok {
			t.Fatalf("%v not running", u)
		}
		r := w.pkgs[k].find(v)
		if r == nil || r.yanked || Compare(v, cur) <= 0 || r.v.text != u.Version {
			t.Fatalf("%v is not a released unyanked newer version as released", u)
		}
		if done[u.DeploymentID+"|"+u.Ecosystem+"|"+u.Package] {
			t.Fatalf("%v twice", u)
		}
		done[u.DeploymentID+"|"+u.Ecosystem+"|"+u.Package] = true
	}
	// rule 3 with requirements, and rule 4 by a far larger depth-first search than plans use
	st := newPlanState(w, p.Day, slots)
	st.left = 1 << 40
	for _, u := range p.Upgrades {
		d := w.deps[u.DeploymentID]
		k := pkgKey{u.Ecosystem, u.Package}
		v, _ := ParseVersion(u.Ecosystem, u.Version)
		st.dep(d).moves[k] = w.pkgs[k].find(v)
	}
	for _, c := range st.ctx {
		if !c.valid(nil) {
			t.Fatalf("rule 3: %s breaks a requirement", c.d.id)
		}
	}
	st.taken = taken
	if taken == slots {
		return
	}
	for _, id := range w.depOrder {
		d := w.deps[id]
		if !d.available(p.Day) {
			continue
		}
		for _, e := range d.open {
			c := st.dep(d)
			if c.moves[e.adv.key] != nil {
				continue
			}
			if set := st.closingSet(c, e.adv.key, st.closers(c, e), false, 200000); set != nil {
				t.Fatalf("rule 4: %d of %d slots while %s %v would close %s", taken, slots, d.id, set, e.adv.id)
			}
		}
	}
}

var ecos = []string{Plain, Wren, Heron, Crane}

// spell writes the n-th release of an ecosystem, sometimes in another way.
func spell(eco string, n int, alt bool) string {
	major, minor := 1+n/5, n%5
	switch eco {
	case Plain:
		return fmt.Sprintf("%d.%d.0", major, minor)
	case Wren:
		if alt {
			return fmt.Sprintf("%d.%d.0+b%d", major, minor, n)
		}
		return fmt.Sprintf("%d.%d.0", major, minor)
	case Heron:
		if alt {
			return fmt.Sprintf("0!%d.%d.0", major, minor)
		}
		return fmt.Sprintf("%d.%d", major, minor)
	default:
		if alt {
			return fmt.Sprintf("0:%d.%d-1", major, minor)
		}
		return fmt.Sprintf("%d.%d-1", major, minor)
	}
}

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
	name := func(p int) (string, string) { return ecos[p%4], fmt.Sprintf("lib%03d", p/2) }
	for p := 0; p < pkgs; p++ {
		e, n := name(p)
		for v := 0; v < versions; v++ {
			w.AddRelease(e, n, spell(e, v, false), 0, nil)
		}
	}
	for i := 0; i < deps; i++ {
		var pv []PkgVer
		seen := map[int]bool{}
		for len(pv) < perDep {
			p := int(float64(pkgs) * r.Float64() * r.Float64())
			if seen[p] {
				continue
			}
			seen[p] = true
			e, n := name(p)
			pv = append(pv, PkgVer{e, n, spell(e, r.Intn(versions), r.Intn(3) == 0)})
		}
		w.ApplyScan(fmt.Sprintf("d%03d", i), 0, pv)
	}
	for a := 0; a < advs; a++ {
		p := int(float64(pkgs) * r.Float64() * r.Float64())
		e, n := name(p)
		lo := r.Intn(versions - 1)
		hi := lo + 1 + r.Intn(versions-lo-1)
		ranges := []RangeWire{{sp(spell(e, lo, r.Intn(2) == 0)), sp(spell(e, hi, false))}}
		if r.Intn(10) == 0 {
			ranges = append(ranges, RangeWire{sp(spell(e, hi, false)), nil})
		}
		w.AddAdvisory(Advisory{AdvisoryID: fmt.Sprintf("ADV-%04d", a), Ecosystem: e, Package: n, Ranges: ranges,
			Severity: r.Intn(101), Likelihood: r.Intn(1001)})
		if r.Intn(8) == 0 {
			w.MarkExploited(fmt.Sprintf("ADV-%04d", a), r.Intn(5))
		}
	}
	for y := 0; y < pkgs/3; y++ {
		e, n := name(r.Intn(pkgs))
		w.AddYank(e, n, spell(e, versions-1-r.Intn(3), r.Intn(2) == 0), 1)
	}
	for f := 0; f < deps/5; f++ {
		from := 2 + r.Intn(10)
		w.AddFreeze(fmt.Sprintf("d%03d", r.Intn(deps)), from, from+r.Intn(5), 2)
	}
	return w
}

func TestPlanRulesRandom(t *testing.T) {
	for seed := int64(1); seed <= 30; seed++ {
		w := randomWorld(seed, 60, 24, 80, 8, 12)
		for day := 5; day < 12; day++ {
			slots := []int{0, 1, 3, 20, 1000}[int(seed+int64(day))%5]
			checkRules(t, w, w.BaselinePlan(day, slots), slots)
			p, err := w.Plan(day, slots)
			if err != nil {
				t.Fatal(err)
			}
			checkRules(t, w, p, slots)
		}
	}
}

func TestSnapshotRoundTripAndDeterminism(t *testing.T) {
	a := randomWorld(7, 80, 30, 120, 10, 15)
	b := randomWorld(7, 80, 30, 120, 10, 15)
	doc := snapshot(a)
	c := New()
	if err := c.Import(doc); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(doc, snapshot(c)) {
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
	if !reflect.DeepEqual(all(a, 10, ""), all(c, 10, "")) || sum(a, 10) != sum(c, 10) {
		t.Fatal("imported world differs")
	}
	d := New()
	d.Import(snapshot(a))
	if _, err := d.Plan(6, 3); err == nil || err.Code != CodeAlreadyPlanned {
		t.Error("imported plans forgotten")
	}
}

// legacyDocText is what the frozen stage-1 engine exports for a small world.
const legacyDocText = `{"format":"exposure-engine/1",` +
	`"deployments":[{"deployment_id":"d1","team_id":"t1","criticality":3,"windows":[0,3],` +
	`"packages":[{"package":"libz","version":"1.0.0"}],"last_scan_day":4},` +
	`{"deployment_id":"d2","team_id":"t2","criticality":1,"windows":[1],"packages":[],"last_scan_day":null}],` +
	`"releases":[{"package":"libz","version":"1.0.0","day":0},{"package":"libz","version":"1.2.0","day":0}],` +
	`"advisories":[{"advisory_id":"A1","package":"libz","ranges":[{"introduced":"1.0.0","fixed":"1.2.0"}],` +
	`"severity":75,"likelihood":120,"published_day":3,"exploited_day":9}],` +
	`"exposures":[{"deployment_id":"d1","advisory_id":"A1","version":"1.0.0","opened_day":4,"fix_by":34}],` +
	`"plans":[{"day":7,"slots":12,"upgrades":[{"deployment_id":"d1","package":"libz","version":"1.2.0"}]}]}`

func TestImportLegacy(t *testing.T) {
	w := New()
	if err := w.Import([]byte(legacyDocText)); err != nil {
		t.Fatal(err)
	}
	l := all(w, 10, "")
	if len(l) != 1 || !reflect.DeepEqual(l[0], Exposure{"d1", "A1", Plain, "libz", "1.0.0", []string{"libz"}, 4, 34, true, false}) {
		t.Fatalf("exposures %+v", l)
	}
	d, _ := w.GetDeployment("d1", 100, nil)
	if d.Packages[0] != (PkgVer{Plain, "libz", "1.0.0"}) {
		t.Errorf("packages %+v", d.Packages)
	}
	if p, ok := w.GetPlan(7); !ok || p.Upgrades[0] != (Upgrade{"d1", Plain, "libz", "1.2.0"}) {
		t.Errorf("plan %+v", p)
	}
	if _, err := w.Plan(7, 1); err == nil || err.Code != CodeAlreadyPlanned {
		t.Error("legacy plan forgotten")
	}
	// the quarter continues: plain libz is the package the stage-1 service knew
	if _, err := w.AddRelease(Plain, "libz", "1.2.0", 11, nil); err == nil || err.Code != CodeAlreadyReleased {
		t.Errorf("release after import: %v", err)
	}
	if b := snapshot(w); !bytes.Contains(b, []byte(`"format":"exposure-engine/3"`)) {
		t.Error("export after a legacy import is not format 3")
	}
	// a legacy document with stage-2 fields, or missing a list, is refused
	for _, bad := range []string{
		strings.Replace(legacyDocText, `{"package":"libz","version":"1.0.0","day":0}`, `{"ecosystem":"plain","package":"libz","version":"1.0.0","day":0}`, 1),
		strings.Replace(legacyDocText, `"plans":[`, `"yanks":[],"plans":[`, 1),
		strings.Replace(legacyDocText, `,"plans":[{"day":7,"slots":12,"upgrades":[{"deployment_id":"d1","package":"libz","version":"1.2.0"}]}]`, ``, 1),
		strings.Replace(legacyDocText, `"fix_by":34`, `"fix_by":35`, 1),
	} {
		if err := New().Import([]byte(bad)); err == nil || err.Code != CodeValidation {
			t.Errorf("bad legacy doc imported: %v", err)
		}
	}
}

func TestImportRejects(t *testing.T) {
	w := fleet(t)
	w.ApplyScan("d1", 1, []PkgVer{{Heron, "libz", "1.9.0"}})
	w.AddAdvisory(adv("A1", Heron, 75, 3, rng("1.0", "2.0")))
	w.AddYank(Crane, "libz", "2.0-1", 3)
	w.AddFreeze("d1", 5, 6, 3)
	good := snapshot(w)
	bad := []string{
		``, `{}`, `[]`, `null`, `{"format":"exposure-engine/2"}`, `{"format":"exposure-engine/3"}`,
		string(good) + ` {}`,
		strings.Replace(string(good), `"format"`, `"extra":1,"format"`, 1),
		strings.Replace(string(good), `"opened_day":3`, `"opened_day":4`, 1),
		strings.Replace(string(good), `"version":"1.9.0","opened_day"`, `"version":"1.9","opened_day"`, 1),
		strings.Replace(string(good), `"yanks":[{"ecosystem":"crane","package":"libz","version":"2.0-1"`, `"yanks":[{"ecosystem":"crane","package":"libz","version":"0:2.0-1"`, 1),
		strings.Replace(string(good), `"freezes":[{"deployment_id":"d1","from":5`, `"freezes":[{"deployment_id":"d1","from":2`, 1),
		strings.Replace(string(good), `"yanks":`, `"yanked":`, 1),
		strings.Replace(string(good), `"ecosystem":"heron"`, `"ecosystem":"npm"`, 1),
	}
	target := fleet(t)
	before := snapshot(target)
	for i, doc := range bad {
		if err := target.Import([]byte(doc)); err == nil || err.Code != CodeValidation {
			t.Errorf("bad doc %d imported: %v", i, err)
		}
	}
	if !bytes.Equal(before, snapshot(target)) {
		t.Error("a refused import changed state")
	}
	if err := target.Import(good); err != nil || !bytes.Equal(good, snapshot(target)) {
		t.Errorf("good doc: %v", err)
	}
}

func TestPagingAndTeams(t *testing.T) {
	w := New()
	ids := []string{"d2", "d10", "D1", "d1"}
	var inits []DeploymentInit
	for i, id := range ids {
		inits = append(inits, DeploymentInit{id, fmt.Sprintf("t%d", i%2), 1, []int{0}})
	}
	w.Reset(inits)
	w.AddRelease(Wren, "p", "1.0.0", 0, nil)
	for _, id := range ids {
		w.ApplyScan(id, 0, []PkgVer{{Wren, "p", "1.0.0"}})
	}
	for _, a := range []string{"b", "a", "B"} {
		w.AddAdvisory(Advisory{AdvisoryID: a, Ecosystem: Wren, Package: "p", Severity: 50, Ranges: []RangeWire{{}}})
	}
	want := []string{"D1/B", "D1/a", "D1/b", "d1/B", "d1/a", "d1/b", "d10/B", "d10/a", "d10/b", "d2/B", "d2/a", "d2/b"}
	var paged []string
	var after *[2]string
	for {
		page, more, _ := w.Exposures(0, nil, "", Wren, after, 5)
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
	if page, more, _ := w.Exposures(0, nil, "", "", nil, 12); len(page) != 12 || more {
		t.Error("exact page")
	}
	if page, _, _ := w.ExposuresFor(0, nil, "t0", "", "", nil, 100); len(page) != 6 || page[0].DeploymentID != "D1" {
		t.Errorf("team %v", page)
	}
	if page, _, _ := w.Exposures(0, nil, "", Heron, nil, 100); len(page) != 0 {
		t.Error("heron filter")
	}
}

// TestPlanLatencyAtMaxScale: the spec maxima with everything open, 1000 slots, every release
// requiring up to 10 others in narrow ranges (far denser than any simulated quarter, where
// an exhaustive rule-4 search does not finish; plans bound their searches, so only rule 3
// and latency are held here), and the
// advisories piled onto packages every deployment runs.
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
	name := func(p int) (string, string) { return ecos[p%4], fmt.Sprintf("lib%03d", p) }
	for p := 0; p < 100; p++ {
		e, n := name(p)
		for v := 0; v < 30; v++ {
			// each release requires up to 10 lower packages of its ecosystem near its own
			// release number, so most fixes need requirements mended
			var reqs []Requirement
			for q := p - 4; q >= 0 && len(reqs) < 10; q -= 4 {
				_, qn := name(q)
				lo, hi := max(0, v-2), min(29, v+2)
				reqs = append(reqs, Requirement{qn, RangeWire{sp(spell(e, lo, false)), sp(spell(e, hi, false))}})
			}
			if _, err := w.AddRelease(e, n, spell(e, v, false), 0, reqs); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i := 0; i < 300; i++ {
		var pv []PkgVer
		for p := 0; p < 30; p++ {
			e, n := name(p)
			pv = append(pv, PkgVer{e, n, spell(e, (i+p)%25, i%2 == 0)})
		}
		w.ApplyScan(fmt.Sprintf("d%03d", i), 0, pv)
	}
	for a := 0; a < 600; a++ {
		e, n := name(a % 8)
		lo := a % 24
		w.AddAdvisory(Advisory{AdvisoryID: fmt.Sprintf("A%03d", a), Ecosystem: e, Package: n,
			Ranges:   []RangeWire{{sp(spell(e, lo, false)), sp(spell(e, lo+1+a%5, false))}},
			Severity: a % 101, Likelihood: a % 1001})
	}
	var worst time.Duration
	for day := 1; day <= 7; day++ {
		start := time.Now()
		p, err := w.Plan(day, 1000)
		el := time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		checkRule3(t, w, p, 1000)
		start = time.Now()
		b := w.BaselinePlan(day, 1000)
		if bl := time.Since(start); bl > el {
			el = bl
		}
		checkRule3(t, w, b, 1000)
		if el > worst {
			worst = el
		}
	}
	t.Logf("worst Plan or BaselinePlan at max scale: %v", worst)
	if !raceEnabled && worst > 250*time.Millisecond { // the race detector slows code several fold
		t.Errorf("planning took %v", worst)
	}
}

func BenchmarkPlanMaxScale(b *testing.B) {
	w := randomWorld(3, 300, 100, 600, 30, 30)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w.Propose(i%7, 1000, DefaultOptions)
	}
}

func sum(w *World, now int) Summary {
	s, err := w.Summary(now, nil)
	if err != nil {
		panic(err)
	}
	return s
}

// checkRule3 holds a plan to rule 3 alone: as checkRules without rule 4.
func checkRule3(t *testing.T, w *World, p Plan, slots int) {
	t.Helper()
	if SlotsTaken(p.Upgrades) > slots {
		t.Fatalf("over %d slots", slots)
	}
	st := newPlanState(w, p.Day, slots)
	for _, u := range p.Upgrades {
		d := w.deps[u.DeploymentID]
		k := pkgKey{u.Ecosystem, u.Package}
		v, _ := ParseVersion(u.Ecosystem, u.Version)
		r := w.pkgs[k].find(v)
		c := st.dep(d)
		if r == nil || r.yanked || !d.available(p.Day) || c.moves[k] != nil || Compare(v, d.pkgs[k]) <= 0 {
			t.Fatalf("%+v breaks rule 3", u)
		}
		c.moves[k] = r
	}
	for _, c := range st.ctx {
		if !c.valid(nil) {
			t.Fatalf("rule 3: %s breaks a requirement", c.d.id)
		}
	}
}
