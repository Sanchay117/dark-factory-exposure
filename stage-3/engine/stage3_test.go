package engine

import (
	"bytes"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func reqOf(pkg string, intro, fixed string) Requirement {
	r := Requirement{Package: pkg}
	if intro != "" {
		r.Range.Introduced = sp(intro)
	}
	if fixed != "" {
		r.Range.Fixed = sp(fixed)
	}
	return r
}

func TestRequiresValidationAndRecord(t *testing.T) {
	w := fleet(t)
	r, err := w.AddRelease(Wren, "app", "2.1.0", 3, []Requirement{reqOf("libz", "1.2.0", "2.0.0")})
	if err != nil || len(r.Requires) != 1 || *r.Requires[0].Range.Introduced != "1.2.0" || r.Requires[0].Package != "libz" {
		t.Fatalf("release %+v %v", r, err)
	}
	if r, _ := w.AddRelease(Wren, "app", "2.2.0", 3, nil); r.Requires == nil || len(r.Requires) != 0 {
		t.Error("requires must be [] when there is none")
	}
	before := snapshot(w)
	eleven := make([]Requirement, 11)
	for i := range eleven {
		eleven[i] = reqOf(fmt.Sprintf("p%d", i), "", "")
	}
	for _, reqs := range [][]Requirement{
		eleven,
		{reqOf("app", "", "")}, // its own package
		{reqOf("libz", "", ""), reqOf("libz", "1.0.0", "")}, // twice
		{reqOf("Libz", "", "")},
		{reqOf("libz", "1.0", "")},           // not a wren version
		{reqOf("libz", "2.0.0", "2.0.0+b1")}, // the same version
		{reqOf("libz", "2.0.0", "1.0.0")},    // introduced newer than fixed
		{reqOf("libz", "1.0.0-rc.1", "1.0.0-alpha")},
	} {
		if _, err := w.AddRelease(Wren, "app", "3.0.0", 4, reqs); err == nil || err.Code != CodeValidation {
			t.Errorf("requires %+v: %v", reqs, err)
		}
	}
	if !bytes.Equal(before, snapshot(w)) {
		t.Error("a refused release changed state")
	}
	ten := eleven[:10]
	if _, err := w.AddRelease(Wren, "app", "3.0.0", 4, ten); err != nil {
		t.Errorf("ten requirements: %v", err)
	}
}

// viaWorld: d1 runs wren api, worker, libz, util, tool and cyc-a, cyc-b.
func viaWorld(t *testing.T) *World {
	t.Helper()
	w := New()
	w.Reset([]DeploymentInit{{"d1", "t1", 2, []int{0, 1, 2, 3, 4, 5, 6}}})
	rel := func(pkg, v string, reqs ...Requirement) {
		if _, err := w.AddRelease(Wren, pkg, v, 0, reqs); err != nil {
			t.Fatal(err)
		}
	}
	rel("libz", "1.0.0")
	rel("util", "1.0.0", reqOf("libz", "", ""))
	rel("api", "1.0.0", reqOf("util", "", ""), reqOf("missing", "", ""))
	rel("worker", "1.0.0", reqOf("libz", "9.0.0", "")) // a requirement that does not hold still links
	rel("tool", "1.0.0")
	rel("cyc-a", "1.0.0", reqOf("cyc-b", "", ""))
	rel("cyc-b", "1.0.0", reqOf("cyc-a", "", ""))
	var pkgs []PkgVer
	for _, p := range []string{"api", "worker", "libz", "util", "tool", "cyc-a", "cyc-b"} {
		pkgs = append(pkgs, PkgVer{Wren, p, "1.0.0"})
	}
	if _, err := w.ApplyScan("d1", 0, pkgs); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"api", "worker", "libz", "util", "tool", "cyc-a"} {
		w.AddAdvisory(Advisory{AdvisoryID: "A-" + p, Ecosystem: Wren, Package: p, Severity: 50, Ranges: []RangeWire{{}}})
	}
	return w
}

func TestVia(t *testing.T) {
	w := viaWorld(t)
	got := map[string][]string{}
	for _, e := range all(w, 0, "") {
		got[e.Package] = e.Via
	}
	want := map[string][]string{
		"api":    {"api"},
		"worker": {"worker"},
		"util":   {"api"},
		"libz":   {"api", "worker"}, // reached from two top-level packages, once each
		"tool":   {"tool"},
		"cyc-a":  {}, // a cycle that no top-level package reaches
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("via %v", got)
	}
}

func TestRequirementsInPlans(t *testing.T) {
	// the spec's example: libz, api and worker at 1.0.0; both clients require libz below
	// 1.1.0; api 2.0.0 requires libz >= 1.1.0; worker 2.0.0 requires libz in [1.1.0, 2.0.0)
	build := func() *World {
		w := New()
		w.Reset([]DeploymentInit{{"d1", "t1", 3, []int{0, 1, 2, 3, 4, 5, 6}}})
		for _, v := range []string{"1.0.0", "1.1.0", "2.0.0"} {
			w.AddRelease(Plain, "libz", v, 0, nil)
		}
		w.AddRelease(Plain, "api", "1.0.0", 0, []Requirement{reqOf("libz", "", "1.1.0")})
		w.AddRelease(Plain, "worker", "1.0.0", 0, []Requirement{reqOf("libz", "", "1.1.0")})
		w.AddRelease(Plain, "api", "2.0.0", 0, []Requirement{reqOf("libz", "1.1.0", "")})
		w.AddRelease(Plain, "worker", "2.0.0", 0, []Requirement{reqOf("libz", "1.1.0", "2.0.0")})
		w.ApplyScan("d1", 0, []PkgVer{{Plain, "api", "1.0.0"}, {Plain, "libz", "1.0.0"}, {Plain, "worker", "1.0.0"}})
		w.AddAdvisory(Advisory{AdvisoryID: "A", Ecosystem: Plain, Package: "libz", Severity: 90,
			Ranges: []RangeWire{{nil, sp("1.1.0")}}})
		return w
	}
	for _, slots := range []int{3, 4, 2, 1} {
		w := build()
		for name, p := range map[string]Plan{"plan": w.Propose(1, slots, DefaultOptions), "baseline": w.BaselinePlan(1, slots)} {
			got := map[string]string{}
			for _, u := range p.Upgrades {
				got[u.Package] = u.Version
			}
			want := map[string]string{"api": "2.0.0", "libz": "1.1.0", "worker": "2.0.0"}
			if slots < 3 {
				want = map[string]string{}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s with %d slots: %+v", name, slots, p.Upgrades)
			}
			oracleCheck(t, w, p, slots)
		}
	}
}

// --- a brute-force oracle for rules 3 and 4 on small worlds -----------------------------

type tRel struct {
	v    string
	reqs []Requirement
}

type tWorld struct {
	w        *World
	rels     map[string][]tRel // eco/pkg -> releases
	yanked   map[string]map[string]bool
	running  map[string]map[string]string
	windowed map[string]bool
}

func splitKey(k string) (string, string) {
	e, p, _ := strings.Cut(k, "/")
	return e, p
}

func tCmp(key, a, b string) int {
	e, _ := splitKey(key)
	va, _ := ParseVersion(e, a)
	vb, _ := ParseVersion(e, b)
	return Compare(va, vb)
}

func (tw *tWorld) reqs(key, v string) []Requirement {
	for _, r := range tw.rels[key] {
		if tCmp(key, r.v, v) == 0 {
			return r.reqs
		}
	}
	return nil
}

func (tw *tWorld) holds(key string, v string, rng RangeWire) bool {
	e, _ := splitKey(key)
	r, _ := ParseRange(e, rng.Introduced, rng.Fixed)
	x, _ := ParseVersion(e, v)
	return r.Contains(x)
}

// brokenAfter: does any requirement on or of a moved package fail once moves are carried out?
func (tw *tWorld) brokenAfter(dep string, moves map[string]string) bool {
	run := map[string]string{}
	for k, v := range tw.running[dep] {
		run[k] = v
	}
	for k, v := range moves {
		run[k] = v
	}
	for k, v := range run {
		e, _ := splitKey(k)
		for _, q := range tw.reqs(k, v) {
			dk := e + "/" + q.Package
			_, km := moves[k]
			_, dm := moves[dk]
			if !km && !dm {
				continue
			}
			dv, ok := run[dk]
			if !ok || !tw.holds(dk, dv, q.Range) {
				return true
			}
		}
	}
	return false
}

func tCost(moves map[string]map[string]string) int {
	n := 0
	seen := map[string]bool{}
	for _, m := range moves {
		for k, v := range m {
			if strings.HasPrefix(k, Plain+"/") {
				n++
				continue
			}
			// canonical: the release text it is the same version as
			if !seen[k+"@"+v] {
				seen[k+"@"+v] = true
				n++
			}
		}
	}
	return n
}

func (tw *tWorld) newer(dep, key string) []string {
	var out []string
	for _, r := range tw.rels[key] {
		if !tw.yanked[key][r.v] && tCmp(key, tw.running[dep][key], r.v) < 0 {
			out = append(out, r.v)
		}
	}
	return out
}

// oracleCheck holds a plan to rules 3 and 4 by enumerating every set of upgrades.
func oracleCheck(t *testing.T, w *World, p Plan, slots int) {
	t.Helper()
	tw := mirror(w, p.Day)
	moves := map[string]map[string]string{}
	for _, u := range p.Upgrades {
		key := u.Ecosystem + "/" + u.Package
		if !tw.windowed[u.DeploymentID] {
			t.Fatalf("%+v outside windows", u)
		}
		ok := false
		for _, v := range tw.newer(u.DeploymentID, key) {
			if v == u.Version {
				ok = true
			}
		}
		if !ok {
			t.Fatalf("%+v not a newer unyanked release as released", u)
		}
		if moves[u.DeploymentID] == nil {
			moves[u.DeploymentID] = map[string]string{}
		}
		if _, dup := moves[u.DeploymentID][key]; dup {
			t.Fatalf("%+v twice", u)
		}
		moves[u.DeploymentID][key] = u.Version
	}
	for dep, m := range moves {
		if tw.brokenAfter(dep, m) {
			t.Fatalf("rule 3: %s %v breaks a requirement", dep, m)
		}
	}
	taken := tCost(moves)
	if taken > slots {
		t.Fatalf("%d slots of %d", taken, slots)
	}
	if taken == slots {
		return
	}
	list, _, _ := w.Exposures(p.Day, nil, "", "", nil, 1<<30)
	for _, e := range list {
		key := e.Ecosystem + "/" + e.Package
		if !tw.windowed[e.DeploymentID] || moves[e.DeploymentID][key] != "" {
			continue
		}
		adv := w.advs[e.AdvisoryID]
		var free []string
		for k := range tw.running[e.DeploymentID] {
			if moves[e.DeploymentID][k] == "" {
				free = append(free, k)
			}
		}
		sort.Strings(free)
		var try func(i int, extra map[string]string)
		try = func(i int, extra map[string]string) {
			if i == len(free) {
				v, ok := extra[key]
				if !ok {
					return
				}
				ev, _ := ParseVersion(e.Ecosystem, v)
				if adv.covers(ev) {
					return
				}
				all := map[string]map[string]string{}
				for d, m := range moves {
					all[d] = m
				}
				merged := map[string]string{}
				for k, v := range moves[e.DeploymentID] {
					merged[k] = v
				}
				for k, v := range extra {
					merged[k] = v
				}
				all[e.DeploymentID] = merged
				if tCost(all) <= slots && !tw.brokenAfter(e.DeploymentID, merged) {
					t.Fatalf("rule 4: %d of %d slots while %s %v would close %s", taken, slots,
						e.DeploymentID, extra, e.AdvisoryID)
				}
				return
			}
			try(i+1, extra)
			for _, v := range tw.newer(e.DeploymentID, free[i]) {
				next := map[string]string{free[i]: v}
				for k, x := range extra {
					next[k] = x
				}
				try(i+1, next)
			}
		}
		try(0, map[string]string{})
	}
}

// mirror reads w back into the oracle's terms through its public records.
func mirror(w *World, day int) *tWorld {
	tw := &tWorld{w: w, rels: map[string][]tRel{}, yanked: map[string]map[string]bool{},
		running: map[string]map[string]string{}, windowed: map[string]bool{}}
	for _, r := range w.releases {
		pub := r.public()
		key := pub.Ecosystem + "/" + pub.Package
		tw.rels[key] = append(tw.rels[key], tRel{pub.Version, pub.Requires})
		if tw.yanked[key] == nil {
			tw.yanked[key] = map[string]bool{}
		}
		tw.yanked[key][pub.Version] = r.yanked
	}
	for _, id := range w.depOrder {
		d, _ := w.GetDeployment(id, day, nil)
		tw.running[id] = map[string]string{}
		for _, p := range d.Packages {
			tw.running[id][p.Ecosystem+"/"+p.Package] = p.Version
		}
		tw.windowed[id] = w.deps[id].available(day)
	}
	return tw
}

// tinyWorld: up to 3 deployments, 4 packages of one ecosystem with 3 releases each, random
// requirements (cycles allowed), advisories, a yank and a freeze.
func tinyWorld(seed int64) *World {
	r := rand.New(rand.NewSource(seed))
	eco := []string{Plain, Wren}[r.Intn(2)]
	w := New()
	var inits []DeploymentInit
	nd := 1 + r.Intn(3)
	for i := 0; i < nd; i++ {
		inits = append(inits, DeploymentInit{fmt.Sprintf("d%d", i), "t", 1 + r.Intn(5), []int{0, 1, 2, 3, 4, 5, 6}})
	}
	w.Reset(inits)
	pkgs := []string{"a", "b", "c", "d"}
	vers := []string{"1.0.0", "1.1.0", "2.0.0"}
	bound := func() string {
		if r.Intn(3) == 0 {
			return ""
		}
		return vers[r.Intn(3)]
	}
	for _, p := range pkgs {
		for _, v := range vers {
			var reqs []Requirement
			for _, q := range pkgs {
				if q != p && r.Intn(4) == 0 {
					lo, hi := bound(), bound()
					if lo != "" && hi != "" && tCmp(eco+"/x", lo, hi) >= 0 {
						lo = ""
					}
					reqs = append(reqs, reqOf(q, lo, hi))
				}
			}
			if _, err := w.AddRelease(eco, p, v, 0, reqs); err != nil {
				panic(err)
			}
		}
	}
	for i := 0; i < nd; i++ {
		var pv []PkgVer
		for _, p := range pkgs {
			if r.Intn(5) != 0 {
				pv = append(pv, PkgVer{eco, p, vers[r.Intn(2)]})
			}
		}
		w.ApplyScan(fmt.Sprintf("d%d", i), 0, pv)
	}
	for a := 0; a < 1+r.Intn(4); a++ {
		hi := vers[1+r.Intn(2)]
		w.AddAdvisory(Advisory{AdvisoryID: fmt.Sprintf("A%d", a), Ecosystem: eco, Package: pkgs[r.Intn(4)],
			Severity: r.Intn(101), Likelihood: r.Intn(1001), Ranges: []RangeWire{{nil, sp(hi)}}})
	}
	if r.Intn(3) == 0 {
		w.AddYank(eco, pkgs[r.Intn(4)], vers[1+r.Intn(2)], 0)
	}
	if r.Intn(4) == 0 {
		w.AddFreeze("d0", 1, 1, 0)
	}
	return w
}

func TestRulesAgainstOracle(t *testing.T) {
	for seed := int64(1); seed <= 400; seed++ {
		w := tinyWorld(seed)
		for _, slots := range []int{0, 1, 2, 3, 5} {
			oracleCheck(t, w, w.Propose(1, slots, DefaultOptions), slots)
			oracleCheck(t, w, w.BaselinePlan(1, slots), slots)
		}
	}
}

// --- reading the past -------------------------------------------------------------------

func TestAsOf(t *testing.T) {
	w := fleet(t)
	w.ApplyScan("d1", 1, []PkgVer{{Heron, "libz", "1.9"}})
	w.AddAdvisory(adv("H", Heron, 95, 2, rng("1.0", "2.0"))) // fix_by 9
	w.ApplyChange("d1", 3, ip(5), []int{1})
	w.ApplyScan("d1", 4, []PkgVer{{Heron, "libz", "1.9.0"}}) // same version, another text
	w.MarkExploited("H", 5)
	w.ApplyScan("d1", 6, []PkgVer{{Heron, "libz", "2.0"}}) // closes
	w.ApplyScan("d1", 6, []PkgVer{{Heron, "libz", "1.9"}}) // and opens again the same day
	w.ApplyScan("d1", 8, []PkgVer{{Heron, "libz", "2.1"}}) // closes
	now := 12
	at := func(day int) []Exposure {
		l, _, err := w.Exposures(now, &day, "", "", nil, 100)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	if l := at(1); len(l) != 0 {
		t.Errorf("day 1: %+v", l)
	}
	if l := at(2); len(l) != 1 || !reflect.DeepEqual(l[0], Exposure{"d1", "H", Heron, "libz", "1.9", []string{"libz"}, 2, 9, false, false}) {
		t.Errorf("day 2: %+v", l)
	}
	if l := at(4); len(l) != 1 || l[0].Version != "1.9.0" || l[0].Exploited {
		t.Errorf("day 4: %+v", l)
	}
	if l := at(5); len(l) != 1 || !l[0].Exploited || l[0].Overdue {
		t.Errorf("day 5: %+v", l)
	}
	if l := at(6); len(l) != 1 || l[0].OpenedDay != 6 || l[0].FixBy != 13 || l[0].Version != "1.9" {
		t.Errorf("day 6: %+v", l)
	}
	if l := at(8); len(l) != 0 {
		t.Errorf("day 8: %+v", l)
	}
	d5 := 5
	if s, _ := w.Summary(now, &d5); s != (Summary{5, 1, 0, 1, 5 * 95 * 10}) {
		t.Errorf("summary day 5 %+v", s)
	}
	d2 := 2
	if s, _ := w.Summary(now, &d2); s != (Summary{2, 1, 0, 0, 3 * 95}) {
		t.Errorf("summary day 2 %+v", s)
	}
	d, _ := w.GetDeployment("d1", now, &d2)
	if d.Criticality != 3 || !reflect.DeepEqual(d.Windows, []int{3, 0}) || *d.LastScanDay != 1 || d.Packages[0].Version != "1.9" {
		t.Errorf("deployment day 2 %+v", d)
	}
	d0 := 0
	if d, _ := w.GetDeployment("d1", now, &d0); d.LastScanDay != nil || len(d.Packages) != 0 {
		t.Errorf("deployment day 0 %+v", d)
	}
	d6 := 6
	if d, _ := w.GetDeployment("d1", now, &d6); d.Criticality != 5 || *d.LastScanDay != 6 || d.Packages[0].Version != "1.9" {
		t.Errorf("deployment day 6 %+v", d)
	}
	for _, bad := range []int{-1, 13} {
		b := bad
		if _, _, err := w.Exposures(now, &b, "", "", nil, 100); err == nil || err.Code != CodeValidation {
			t.Errorf("as_of %d accepted", bad)
		}
		if _, err := w.Summary(now, &b); err == nil {
			t.Errorf("summary as_of %d accepted", bad)
		}
		if _, err := w.GetDeployment("d1", now, &b); err == nil {
			t.Errorf("deployment as_of %d accepted", bad)
		}
	}
	if _, err := w.GetDeployment("nope", now, &d2); err == nil || err.Code != CodeNotFound {
		t.Error("404 before 422")
	}
	// a snapshot keeps the past
	c := New()
	if err := c.Import(snapshot(w)); err != nil {
		t.Fatal(err)
	}
	for day := 0; day <= now; day++ {
		dd := day
		a, _, _ := w.Exposures(now, &dd, "", "", nil, 100)
		b, _, _ := c.Exposures(now, &dd, "", "", nil, 100)
		sa, _ := w.Summary(now, &dd)
		sb, _ := c.Summary(now, &dd)
		da, _ := w.GetDeployment("d1", now, &dd)
		db, _ := c.GetDeployment("d1", now, &dd)
		if !reflect.DeepEqual(a, b) || sa != sb || !reflect.DeepEqual(da, db) {
			t.Fatalf("day %d differs after a round trip", day)
		}
	}
	if !bytes.Equal(snapshot(w), snapshot(c)) {
		t.Error("round trip differs")
	}
}

const stage2DocText = `{"format":"exposure-engine/2",` +
	`"deployments":[{"deployment_id":"d1","team_id":"t1","criticality":3,"windows":[0,3],` +
	`"packages":[{"ecosystem":"heron","package":"libz","version":"1.9.0"}],"last_scan_day":4}],` +
	`"releases":[{"ecosystem":"heron","package":"libz","version":"1.9","day":0},{"ecosystem":"heron","package":"libz","version":"2.0","day":0}],` +
	`"yanks":[{"ecosystem":"heron","package":"libz","version":"2.0","day":5}],` +
	`"freezes":[{"deployment_id":"d1","from":6,"until":7,"day":5}],` +
	`"advisories":[{"advisory_id":"A1","ecosystem":"heron","package":"libz","ranges":[{"introduced":null,"fixed":"2.0"}],` +
	`"severity":75,"likelihood":120,"published_day":3,"exploited_day":null}],` +
	`"exposures":[{"deployment_id":"d1","advisory_id":"A1","version":"1.9.0","opened_day":4,"fix_by":34}],` +
	`"plans":[{"day":5,"slots":3,"upgrades":[]}]}`

func TestImportStage2(t *testing.T) {
	w := New()
	if err := w.Import([]byte(stage2DocText)); err != nil {
		t.Fatal(err)
	}
	w.SetHistoryFloor(7)
	l, _, _ := w.Exposures(9, nil, "", "", nil, 100)
	if len(l) != 1 || !reflect.DeepEqual(l[0], Exposure{"d1", "A1", Heron, "libz", "1.9.0", []string{"libz"}, 4, 34, false, false}) {
		t.Fatalf("exposures %+v", l)
	}
	d6, d7 := 6, 7
	if _, _, err := w.Exposures(9, &d6, "", "", nil, 100); err == nil {
		t.Error("as_of below the imported day accepted")
	}
	if l, _, err := w.Exposures(9, &d7, "", "", nil, 100); err != nil || len(l) != 1 {
		t.Errorf("as_of at the imported day: %v %v", l, err)
	}
	if d, err := w.GetDeployment("d1", 9, &d7); err != nil || *d.LastScanDay != 4 || d.Criticality != 3 {
		t.Errorf("deployment %+v %v", d, err)
	}
	if r, _ := w.AddRelease(Heron, "libz", "2.1", 9, nil); r.Requires == nil {
		t.Error("requires")
	}
	if p := w.Propose(7, 3, DefaultOptions); len(p.Upgrades) != 0 {
		t.Errorf("frozen deployment planned: %+v", p)
	}
	if w.HistoryFloor() != 7 {
		t.Error("floor")
	}
	c := New()
	c.Import(snapshot(w))
	if c.HistoryFloor() != 7 || !bytes.Equal(snapshot(c), snapshot(w)) {
		t.Error("floor lost in a round trip")
	}
	for _, bad := range []string{
		strings.Replace(stage2DocText, `"day":0}`, `"day":0,"requires":[]}`, 1),
		strings.Replace(stage2DocText, `"yanks":[`, `"floor":0,"yanks":[`, 1),
		strings.Replace(stage2DocText, `"fix_by":34`, `"fix_by":34,"closed_day":null`, 1),
	} {
		if err := New().Import([]byte(bad)); err == nil {
			t.Error("a stage-2 document with stage-3 fields imported")
		}
	}
}
