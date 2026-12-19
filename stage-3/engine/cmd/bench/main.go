// Command bench plays stage-3 quarters (JSON dumps of world_3.make_quarter) against the
// engine in-process, the way world_3.World plays them over HTTP: it holds every plan to
// rules 3 and 4 with its own port of the simulator's requirement checks and search, checks
// the exposures (with via) every day and reads of the past at the end, and prints each
// policy's loss and plan latency.
//
//	go run ./engine/cmd/bench [-par N] [-variants g:e:m:b,...] quarters/*.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"exposure/engine"
)

type rangeRow struct {
	Introduced *string `json:"introduced"`
	Fixed      *string `json:"fixed"`
}

type reqRow struct {
	Package string   `json:"package"`
	Range   rangeRow `json:"range"`
}

type quarter struct {
	Reset struct {
		Deployments []struct {
			ID          string `json:"deployment_id"`
			Team        string `json:"team_id"`
			Criticality int    `json:"criticality"`
			Windows     []int  `json:"windows"`
		} `json:"deployments"`
	} `json:"reset"`
	Initial map[string]map[string]string `json:"initial"`
	Days    []struct {
		Releases []struct {
			Ecosystem string   `json:"ecosystem"`
			Package   string   `json:"package"`
			Version   string   `json:"version"`
			Requires  []reqRow `json:"requires"`
		} `json:"releases"`
		Advisories []struct {
			ID         string     `json:"advisory_id"`
			Ecosystem  string     `json:"ecosystem"`
			Package    string     `json:"package"`
			Ranges     []rangeRow `json:"ranges"`
			Severity   int        `json:"severity"`
			Likelihood int        `json:"likelihood"`
		} `json:"advisories"`
		Exploited []string `json:"exploited"`
		Yanks     []struct {
			Ecosystem string `json:"ecosystem"`
			Package   string `json:"package"`
			Version   string `json:"version"`
		} `json:"yanks"`
		Freezes []struct {
			ID    string `json:"deployment_id"`
			From  int    `json:"from"`
			Until int    `json:"until"`
		} `json:"freezes"`
		Deploys []struct {
			ID       string             `json:"deployment_id"`
			Packages map[string]*string `json:"packages"`
		} `json:"deploys"`
		Changes []struct {
			ID          string `json:"deployment_id"`
			Criticality *int   `json:"criticality"`
			Windows     []int  `json:"windows"`
		} `json:"changes"`
		Slots int `json:"slots"`
	} `json:"days"`
}

func eco(e string) string {
	if e == "" {
		return engine.Plain
	}
	return e
}

func ecoOf(key string) string { return strings.Split(key, "/")[0] }

func ver(key, text string) engine.Version {
	v, ok := engine.ParseVersion(ecoOf(key), text)
	if !ok {
		panic("bad version " + key + " " + text)
	}
	return v
}

func older(key, a, b string) bool { return engine.Compare(ver(key, a), ver(key, b)) < 0 }
func same(key, a, b string) bool  { return engine.Compare(ver(key, a), ver(key, b)) == 0 }

func inRange(key, v string, r engine.Range) bool { return r.Contains(ver(key, v)) }

type adv struct {
	key       string
	ranges    []engine.Range
	sev       int
	exploited *int
}

func (a *adv) covers(v string) bool {
	pv := ver(a.key, v)
	for _, r := range a.ranges {
		if r.Contains(pv) {
			return true
		}
	}
	return false
}

type need struct {
	dep string
	rng engine.Range
}

type policy struct {
	name string
	plan func(w *engine.World, day, slots int) engine.Plan
}

type result struct {
	loss      int64
	plans     []time.Duration
	upgrades  int
	slotsUsed int
	violation string
}

type pairKey struct{ dep, adv string }

type row struct {
	Dep, Adv, Eco, Pkg, Version string
	Via                         []string
	Opened, FixBy               int
	Exploited, Overdue          bool
}

// sim holds the world's own account, as world_3.World keeps it.
type sim struct {
	releases map[string][]string
	wants    map[string][][2]any // key -> [(version, []need)]
	yanked   map[string][]string
	frozen   map[string][][2]int
	windows  map[string][]int
	settings map[string][][2]int
	advs     map[string]*adv
	byPkg    map[string][]string
	reported map[string]map[string]string
	scans    map[string][][2]any // dep -> [(day, packages)]
}

func (s *sim) needs(key, v string) []need {
	for _, w := range s.wants[key] {
		if same(key, w[0].(string), v) {
			return w[1].([]need)
		}
	}
	return nil
}

func (s *sim) targets(key string) []string {
	var out []string
	for _, v := range s.releases[key] {
		gone := false
		for _, y := range s.yanked[key] {
			if same(key, v, y) {
				gone = true
			}
		}
		if !gone {
			out = append(out, v)
		}
	}
	return out
}

func (s *sim) crit(dep string, day int) int {
	c := 0
	for _, st := range s.settings[dep] {
		if st[0] <= day {
			c = st[1]
		}
	}
	return c
}

func (s *sim) holding(pkgs map[string]string) map[string]string {
	out := map[string]string{}
	for p, v := range pkgs {
		for _, id := range s.byPkg[p] {
			if s.advs[id].covers(v) {
				out[id] = p
			}
		}
	}
	return out
}

// tops ports world_3.tops.
func (s *sim) tops(running map[string]string) map[string][]string {
	edges := map[string][]string{}
	required := map[string]bool{}
	for k, v := range running {
		for _, n := range s.needs(k, v) {
			if _, ok := running[n.dep]; ok {
				edges[k] = append(edges[k], n.dep)
				required[n.dep] = true
			}
		}
	}
	via := map[string]map[string]bool{}
	for k := range running {
		via[k] = map[string]bool{}
	}
	for _, top := range sortedKeys(running) {
		if required[top] {
			continue
		}
		seen := map[string]bool{}
		stack := []string{top}
		for len(stack) > 0 {
			k := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if !seen[k] {
				seen[k] = true
				via[k][strings.Split(top, "/")[1]] = true
				stack = append(stack, edges[k]...)
			}
		}
	}
	out := map[string][]string{}
	for k, names := range via {
		list := []string{}
		for n := range names {
			list = append(list, n)
		}
		sort.Strings(list)
		out[k] = list
	}
	return out
}

type up struct{ dep, key, v string }

// broken ports world_3.World.broken.
func (s *sim) broken(dep string, ups []up) (holder, need0 string, rng engine.Range, bad bool) {
	running := map[string]string{}
	for k, v := range s.reported[dep] {
		running[k] = v
	}
	moved := map[string]bool{}
	for _, u := range ups {
		if u.dep == dep {
			running[u.key] = u.v
			moved[u.key] = true
		}
	}
	for _, k := range sortedKeys(running) {
		for _, n := range s.needs(k, running[k]) {
			if moved[k] || moved[n.dep] {
				v, ok := running[n.dep]
				if !ok || !inRange(n.dep, v, n.rng) {
					return k, n.dep, n.rng, true
				}
			}
		}
	}
	return "", "", engine.Range{}, false
}

// cost: a plain upgrade takes a slot, other upgrades of one package to one version share.
func cost(ups []up) int {
	n := 0
	seen := map[string][]string{}
	for _, u := range ups {
		if ecoOf(u.key) == engine.Plain {
			n++
			continue
		}
		dup := false
		for _, v := range seen[u.key] {
			if same(u.key, v, u.v) {
				dup = true
			}
		}
		if !dup {
			seen[u.key] = append(seen[u.key], u.v)
			n++
		}
	}
	return n
}

// closing ports world_3.World.closing.
func (s *sim) closing(ups []up, slots int, done map[[2]string]bool, dep string, targets []string, key string) bool {
	running := s.reported[dep]
	seen := map[string]bool{}
	newer := func(p string) []string {
		var out []string
		if done[[2]string{dep, p}] {
			return nil
		}
		cur, ok := running[p]
		if !ok {
			return nil
		}
		for _, v := range s.targets(p) {
			if older(p, cur, v) {
				out = append(out, v)
			}
		}
		return out
	}
	var search func(chosen map[string]string) bool
	search = func(chosen map[string]string) bool {
		var parts []string
		for k, v := range chosen {
			parts = append(parts, k+"@"+v)
		}
		sort.Strings(parts)
		sig := strings.Join(parts, " ")
		if seen[sig] {
			return false
		}
		seen[sig] = true
		extra := append([]up{}, ups...)
		for _, k := range sortedKeys(chosen) {
			extra = append(extra, up{dep, k, chosen[k]})
		}
		if cost(extra) > slots {
			return false
		}
		holder, d, rng, bad := s.broken(dep, extra)
		if !bad {
			return true
		}
		type opt struct{ k, v string }
		var options []opt
		if _, in := chosen[d]; !in {
			for _, v := range newer(d) {
				if inRange(d, v, rng) {
					options = append(options, opt{d, v})
				}
			}
		}
		if _, in := chosen[holder]; !in {
			for _, v := range newer(holder) {
				options = append(options, opt{holder, v})
			}
		}
		for _, o := range options {
			next := map[string]string{o.k: o.v}
			for k, v := range chosen {
				next[k] = v
			}
			if search(next) {
				return true
			}
		}
		return false
	}
	for _, v := range targets {
		if search(map[string]string{key: v}) {
			return true
		}
	}
	return false
}

// play mirrors world_3.World.step for every day of q.
func play(q *quarter, pol policy) result {
	w := engine.New()
	var inits []engine.DeploymentInit
	s := &sim{releases: map[string][]string{}, wants: map[string][][2]any{}, yanked: map[string][]string{},
		frozen: map[string][][2]int{}, windows: map[string][]int{}, settings: map[string][][2]int{},
		advs: map[string]*adv{}, byPkg: map[string][]string{}, reported: map[string]map[string]string{},
		scans: map[string][][2]any{}}
	for _, d := range q.Reset.Deployments {
		inits = append(inits, engine.DeploymentInit{DeploymentID: d.ID, TeamID: d.Team,
			Criticality: d.Criticality, Windows: d.Windows})
		s.windows[d.ID] = d.Windows
		s.settings[d.ID] = [][2]int{{0, d.Criticality}}
	}
	if err := w.Reset(inits); err != nil {
		panic(err)
	}
	truth := map[string]map[string]string{}
	for _, d := range q.Reset.Deployments {
		truth[d.ID] = map[string]string{}
		for p, v := range q.Initial[d.ID] {
			truth[d.ID][p] = v
		}
	}
	began := map[pairKey]int{}
	opened := map[pairKey]int{} // as told
	ends := map[int][]row{}
	var res result
	fail := func(day int, f string, args ...any) result {
		res.violation = fmt.Sprintf("day %d: ", day) + fmt.Sprintf(f, args...)
		return res
	}
	told := func(dep string, day int) {
		hold := s.holding(s.reported[dep])
		for k := range opened {
			if k.dep == dep {
				if _, ok := hold[k.adv]; !ok {
					delete(opened, k)
				}
			}
		}
		for id := range hold {
			if _, ok := opened[pairKey{dep, id}]; !ok {
				opened[pairKey{dep, id}] = day
			}
		}
	}
	accepted := 0
	for day, ev := range q.Days {
		accepted = day
		for _, r := range ev.Releases {
			var reqs []engine.Requirement
			var needs []need
			key := eco(r.Ecosystem) + "/" + r.Package
			for _, rq := range r.Requires {
				reqs = append(reqs, engine.Requirement{Package: rq.Package,
					Range: engine.RangeWire{Introduced: rq.Range.Introduced, Fixed: rq.Range.Fixed}})
				rng, ok := engine.ParseRange(eco(r.Ecosystem), rq.Range.Introduced, rq.Range.Fixed)
				if !ok {
					panic("requirement range")
				}
				needs = append(needs, need{eco(r.Ecosystem) + "/" + rq.Package, rng})
			}
			if _, err := w.AddRelease(eco(r.Ecosystem), r.Package, r.Version, day, reqs); err != nil {
				return fail(day, "release %v", err)
			}
			s.releases[key] = append(s.releases[key], r.Version)
			s.wants[key] = append(s.wants[key], [2]any{r.Version, needs})
		}
		for _, a := range ev.Advisories {
			key := eco(a.Ecosystem) + "/" + a.Package
			in := engine.Advisory{AdvisoryID: a.ID, Ecosystem: eco(a.Ecosystem), Package: a.Package,
				Severity: a.Severity, Likelihood: a.Likelihood, PublishedDay: day}
			mine := &adv{key: key, sev: a.Severity}
			for _, r := range a.Ranges {
				in.Ranges = append(in.Ranges, engine.RangeWire{Introduced: r.Introduced, Fixed: r.Fixed})
				rr, _ := engine.ParseRange(eco(a.Ecosystem), r.Introduced, r.Fixed)
				mine.ranges = append(mine.ranges, rr)
			}
			if _, err := w.AddAdvisory(in); err != nil {
				return fail(day, "advisory %v", err)
			}
			s.advs[a.ID] = mine
			s.byPkg[key] = append(s.byPkg[key], a.ID)
			for dep, pkgs := range s.reported {
				if _, ok := pkgs[key]; ok {
					told(dep, day)
				}
			}
		}
		for _, id := range ev.Exploited {
			if _, err := w.MarkExploited(id, day); err != nil {
				return fail(day, "exploited %v", err)
			}
			d := day
			s.advs[id].exploited = &d
		}
		for _, y := range ev.Yanks {
			if _, err := w.AddYank(eco(y.Ecosystem), y.Package, y.Version, day); err != nil {
				return fail(day, "yank %v", err)
			}
			key := eco(y.Ecosystem) + "/" + y.Package
			s.yanked[key] = append(s.yanked[key], y.Version)
		}
		for _, f := range ev.Freezes {
			if _, err := w.AddFreeze(f.ID, f.From, f.Until, day); err != nil {
				return fail(day, "freeze %v", err)
			}
			s.frozen[f.ID] = append(s.frozen[f.ID], [2]int{f.From, f.Until})
		}
		for _, c := range ev.Changes {
			if _, err := w.ApplyChange(c.ID, day, c.Criticality, c.Windows); err != nil {
				return fail(day, "change %v", err)
			}
			if c.Windows != nil {
				s.windows[c.ID] = c.Windows
			}
			cr := s.crit(c.ID, day)
			if c.Criticality != nil {
				cr = *c.Criticality
			}
			s.settings[c.ID] = append(s.settings[c.ID], [2]int{day, cr})
		}
		for _, dep := range ev.Deploys {
			for p, v := range dep.Packages {
				if v == nil {
					delete(truth[dep.ID], p)
				} else {
					truth[dep.ID][p] = *v
				}
			}
		}
		for _, d := range q.Reset.Deployments { // the scanner reports every change
			if rep, ok := s.reported[d.ID]; ok && sameMap(rep, truth[d.ID]) {
				continue
			}
			var pkgs []engine.PkgVer
			for _, key := range sortedKeys(truth[d.ID]) {
				e, p, _ := strings.Cut(key, "/")
				pkgs = append(pkgs, engine.PkgVer{Ecosystem: e, Package: p, Version: truth[d.ID][key]})
			}
			if _, err := w.ApplyScan(d.ID, day, pkgs); err != nil {
				return fail(day, "scan %v", err)
			}
			s.reported[d.ID] = copyMap(truth[d.ID])
			s.scans[d.ID] = append(s.scans[d.ID], [2]any{day, copyMap(truth[d.ID])})
			told(d.ID, day)
		}
		windowed := func(dep string) bool {
			for _, f := range s.frozen[dep] {
				if f[0] <= day && day <= f[1] {
					return false
				}
			}
			for _, x := range s.windows[dep] {
				if x == day%7 {
					return true
				}
			}
			return false
		}
		start := time.Now()
		plan := pol.plan(w, day, ev.Slots)
		res.plans = append(res.plans, time.Since(start))
		var ups []up
		done := map[[2]string]bool{}
		for _, u := range plan.Upgrades {
			key := u.Ecosystem + "/" + u.Package
			running, runs := s.reported[u.DeploymentID][key]
			allowed := false
			for _, v := range s.targets(key) {
				if same(key, v, u.Version) {
					allowed = true
				}
			}
			switch {
			case !windowed(u.DeploymentID):
				return fail(day, "%v outside windows or frozen", u)
			case !runs:
				return fail(day, "%v not running", u)
			case !allowed || !older(key, running, u.Version):
				return fail(day, "%v not a newer unyanked release", u)
			case done[[2]string{u.DeploymentID, key}]:
				return fail(day, "%v twice", u)
			}
			done[[2]string{u.DeploymentID, key}] = true
			ups = append(ups, up{u.DeploymentID, key, u.Version})
		}
		deps := map[string]bool{}
		for _, u := range ups {
			deps[u.dep] = true
		}
		for _, dep := range sortedKeys2(deps) {
			if h, n, _, bad := s.broken(dep, ups); bad {
				return fail(day, "rule 3: %s: %s requires %s, broken", dep, h, n)
			}
		}
		taken := cost(ups)
		if taken > ev.Slots {
			return fail(day, "%d slots > %d", taken, ev.Slots)
		}
		list, more, err := w.Exposures(day, nil, "", "", nil, 1<<30)
		if err != nil || more {
			return fail(day, "listing %v", err)
		}
		if taken < ev.Slots {
			for _, e := range list {
				key := e.Ecosystem + "/" + e.Package
				if done[[2]string{e.DeploymentID, key}] || !windowed(e.DeploymentID) {
					continue
				}
				var closers []string
				for _, v := range s.targets(key) {
					if older(key, e.Version, v) && !s.advs[e.AdvisoryID].covers(v) {
						closers = append(closers, v)
					}
				}
				if len(closers) > 0 && s.closing(ups, ev.Slots, done, e.DeploymentID, closers, key) {
					return fail(day, "rule 4: %d of %d slots while a set of %s would close %s",
						taken, ev.Slots, e.DeploymentID, e.AdvisoryID)
				}
			}
		}
		// the service's exposures are what it was told, with via
		var want []row
		for _, dep := range sortedKeys2(s.reported) {
			pkgs := s.reported[dep]
			hold := s.holding(pkgs)
			if len(hold) == 0 {
				continue
			}
			via := s.tops(pkgs)
			for _, id := range sortedKeys(hold) {
				key := hold[id]
				a := s.advs[id]
				o := opened[pairKey{dep, id}]
				fb := engine.FixBy(o, a.sev)
				want = append(want, row{dep, id, ecoOf(key), strings.Split(key, "/")[1], pkgs[key], via[key], o, fb,
					a.exploited != nil, accepted > fb})
			}
		}
		var got []row
		for _, e := range list {
			got = append(got, row{e.DeploymentID, e.AdvisoryID, e.Ecosystem, e.Package, e.Version, e.Via,
				e.OpenedDay, e.FixBy, e.Exploited, e.Overdue})
		}
		if !reflect.DeepEqual(got, want) {
			n := 0
			for n < len(got) && n < len(want) && reflect.DeepEqual(got[n], want[n]) {
				n++
			}
			var g, wnt any
			if n < len(got) {
				g = got[n]
			}
			if n < len(want) {
				wnt = want[n]
			}
			return fail(day, "exposures differ (%d listed, %d told): first %+v vs %+v", len(got), len(want), g, wnt)
		}
		ends[day] = want
		res.upgrades += len(plan.Upgrades)
		res.slotsUsed += taken
		for _, u := range ups {
			truth[u.dep][u.key] = u.v
		}
		next := map[pairKey]int{}
		for _, d := range q.Reset.Deployments {
			for id := range s.holding(truth[d.ID]) {
				k := pairKey{d.ID, id}
				if b, ok := began[k]; ok {
					next[k] = b
				} else {
					next[k] = day
				}
				a := s.advs[id]
				res.loss += engine.Weight(s.crit(d.ID, day), a.sev, a.exploited, day, engine.FixBy(next[k], a.sev))
			}
		}
		began = next
	}
	// reads of the past: the first day, every seventh and the day before the last
	last := len(q.Days) - 1
	for day := 0; day < last; day++ {
		if day%7 != 0 && day != last-1 {
			continue
		}
		asOf := day
		list, more, err := w.Exposures(last, &asOf, "", "", nil, 1<<30)
		if err != nil || more {
			return fail(day, "as_of listing %v", err)
		}
		var got []row
		for _, e := range list {
			got = append(got, row{e.DeploymentID, e.AdvisoryID, e.Ecosystem, e.Package, e.Version, e.Via,
				e.OpenedDay, e.FixBy, e.Exploited, e.Overdue})
		}
		want := ends[day]
		if !reflect.DeepEqual(got, want) {
			return fail(day, "as_of exposures differ (%d vs %d)", len(got), len(want))
		}
		sum, _ := w.Summary(last, &asOf)
		var risk int64
		over, expl := 0, 0
		for _, r := range want {
			var ed *int
			if r.Exploited {
				ed = &asOf
			}
			risk += engine.Weight(s.crit(r.Dep, day), s.advs[r.Adv].sev, ed, day, r.FixBy)
			if r.Overdue {
				over++
			}
			if r.Exploited {
				expl++
			}
		}
		if sum != (engine.Summary{Day: day, OpenExposures: len(want), Overdue: over, ExploitedOpen: expl, Risk: risk}) {
			return fail(day, "as_of summary %+v", sum)
		}
		for _, d := range q.Reset.Deployments {
			got, err := w.GetDeployment(d.ID, last, &asOf)
			if err != nil {
				return fail(day, "as_of deployment %v", err)
			}
			var scan map[string]string
			var scanDay *int
			for _, sc := range s.scans[d.ID] {
				if sc[0].(int) <= day {
					sd := sc[0].(int)
					scan, scanDay = sc[1].(map[string]string), &sd
				}
			}
			if got.Criticality != s.crit(d.ID, day) || len(got.Packages) != len(scan) ||
				(scanDay == nil) != (got.LastScanDay == nil) || (scanDay != nil && *scanDay != *got.LastScanDay) {
				return fail(day, "as_of deployment %s %+v", d.ID, got)
			}
			for _, pv := range got.Packages {
				if scan[pv.Ecosystem+"/"+pv.Package] != pv.Version {
					return fail(day, "as_of deployment %s package %+v", d.ID, pv)
				}
			}
		}
	}
	return res
}

func sameMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func copyMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedKeys2[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func pct(ds []time.Duration, p float64) time.Duration {
	s := append([]time.Duration(nil), ds...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[int(p*float64(len(s)-1))]
}

func main() {
	variants := flag.String("variants", "", "optimizer variants to play too, gapmult:extra:exploitmean:bundles,...")
	par := flag.Int("par", 1, "quarters played at once (1 for clean latency figures)")
	flag.Parse()
	pols := []policy{
		{"baseline", func(w *engine.World, d, s int) engine.Plan { return w.BaselinePlan(d, s) }},
		{"engine", func(w *engine.World, d, s int) engine.Plan {
			p, err := w.Plan(d, s)
			if err != nil {
				panic(err)
			}
			return p
		}},
	}
	if *variants != "" {
		for _, v := range strings.Split(*variants, ",") {
			var g, e, m, b int
			if _, err := fmt.Sscanf(v, "%d:%d:%d:%d", &g, &e, &m, &b); err != nil {
				panic(err)
			}
			opt := engine.PlanOptions{GapMult: g, ExtraHorizon: e, ExploitMean: m, NoBundles: b == 0}
			pols = append(pols, policy{v, func(w *engine.World, d, s int) engine.Plan {
				return w.Propose(d, s, opt)
			}})
		}
	}
	files := flag.Args()
	results := make([][]result, len(files))
	var wg sync.WaitGroup
	sem := make(chan struct{}, *par)
	for i, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			panic(err)
		}
		q := new(quarter)
		if err := json.Unmarshal(raw, q); err != nil {
			panic(err)
		}
		results[i] = make([]result, len(pols))
		for j, pol := range pols {
			wg.Add(1)
			go func(i, j int, pol policy) {
				defer wg.Done()
				sem <- struct{}{}
				results[i][j] = play(q, pol)
				<-sem
			}(i, j, pol)
		}
	}
	wg.Wait()
	totals := map[string]float64{}
	for i, path := range files {
		base := results[i][0].loss
		for j, pol := range pols {
			r := results[i][j]
			ratio := float64(r.loss) / float64(base)
			totals[pol.name] += ratio
			status := "ok"
			if r.violation != "" {
				status = "VIOLATION " + r.violation
			}
			fmt.Printf("%-28s %-10s loss %12d  vs-baseline %6.3f  upgrades %6d slots %5d  plan p50 %9v p99 %9v max %9v  %s\n",
				filepath.Base(path), pol.name, r.loss, ratio, r.upgrades, r.slotsUsed,
				pct(r.plans, 0.5), pct(r.plans, 0.99), pct(r.plans, 1), status)
		}
	}
	n := float64(len(files))
	for _, pol := range pols {
		fmt.Printf("mean loss ratio %-10s %.3f\n", pol.name, totals[pol.name]/n)
	}
}
