// Command bench plays stage-2 quarters (JSON dumps of world_2.make_quarter) against the
// engine in-process, the way world_2.World plays them over HTTP, and prints each policy's
// loss, rule checks and plan latency.
//
//	go run ./engine/cmd/bench [-par N] [-variants g:e:m:s,...] quarters/*.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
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
			Ecosystem string `json:"ecosystem"`
			Package   string `json:"package"`
			Version   string `json:"version"`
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

func ver(key, text string) engine.Version {
	v, ok := engine.ParseVersion(strings.Split(key, "/")[0], text)
	if !ok {
		panic("bad version " + key + " " + text)
	}
	return v
}

func older(key, a, b string) bool { return engine.Compare(ver(key, a), ver(key, b)) < 0 }
func same(key, a, b string) bool  { return engine.Compare(ver(key, a), ver(key, b)) == 0 }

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

type policy struct {
	name string
	plan func(w *engine.World, day, slots int) engine.Plan
}

type result struct {
	loss       int64
	unclosable int64
	plans      []time.Duration
	upgrades   int
	slotsUsed  int
	violation  string
}

type pairKey struct{ dep, adv string }

// slotCost counts slots independently of the engine: a plain upgrade takes one, the
// upgrades of one other package to the same version share one.
func slotCost(ups []engine.Upgrade) int {
	n := 0
	seen := map[string][]string{}
	for _, u := range ups {
		key := u.Ecosystem + "/" + u.Package
		if u.Ecosystem == engine.Plain {
			n++
			continue
		}
		dup := false
		for _, v := range seen[key] {
			if same(key, v, u.Version) {
				dup = true
			}
		}
		if !dup {
			seen[key] = append(seen[key], u.Version)
			n++
		}
	}
	return n
}

// play mirrors world_2.World.step for every day of q.
func play(q *quarter, pol policy) result {
	w := engine.New()
	var inits []engine.DeploymentInit
	windows := map[string][]int{}
	settings := map[string][][2]int{} // day, criticality
	for _, d := range q.Reset.Deployments {
		inits = append(inits, engine.DeploymentInit{DeploymentID: d.ID, TeamID: d.Team,
			Criticality: d.Criticality, Windows: d.Windows})
		windows[d.ID] = d.Windows
		settings[d.ID] = [][2]int{{0, d.Criticality}}
	}
	if err := w.Reset(inits); err != nil {
		panic(err)
	}
	truth, reported := map[string]map[string]string{}, map[string]map[string]string{}
	for _, d := range q.Reset.Deployments {
		truth[d.ID] = map[string]string{}
		for p, v := range q.Initial[d.ID] {
			truth[d.ID][p] = v
		}
	}
	releases := map[string][]string{}
	yanked := map[string][]string{}
	frozen := map[string][][2]int{}
	advs := map[string]*adv{}
	byPkg := map[string][]string{}
	began := map[pairKey]int{}
	var res result
	fail := func(day int, f string, args ...any) result {
		res.violation = fmt.Sprintf("day %d: ", day) + fmt.Sprintf(f, args...)
		return res
	}
	crit := func(dep string, day int) int {
		c := 0
		for _, s := range settings[dep] {
			if s[0] <= day {
				c = s[1]
			}
		}
		return c
	}
	holding := func(pkgs map[string]string) map[string]string {
		out := map[string]string{}
		for p, v := range pkgs {
			for _, id := range byPkg[p] {
				if advs[id].covers(v) {
					out[id] = p
				}
			}
		}
		return out
	}
	targets := func(key string) []string {
		var out []string
		for _, v := range releases[key] {
			gone := false
			for _, y := range yanked[key] {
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
	for day, ev := range q.Days {
		for _, r := range ev.Releases {
			if _, err := w.AddRelease(eco(r.Ecosystem), r.Package, r.Version, day); err != nil {
				return fail(day, "release %v", err)
			}
			key := eco(r.Ecosystem) + "/" + r.Package
			releases[key] = append(releases[key], r.Version)
		}
		for _, a := range ev.Advisories {
			key := eco(a.Ecosystem) + "/" + a.Package
			in := engine.Advisory{AdvisoryID: a.ID, Ecosystem: eco(a.Ecosystem), Package: a.Package,
				Severity: a.Severity, Likelihood: a.Likelihood, PublishedDay: day}
			mine := &adv{key: key, sev: a.Severity}
			for _, r := range a.Ranges {
				in.Ranges = append(in.Ranges, engine.RangeWire{Introduced: r.Introduced, Fixed: r.Fixed})
				rr, ok := engine.ParseRange(eco(a.Ecosystem), r.Introduced, r.Fixed)
				if !ok {
					panic("range")
				}
				mine.ranges = append(mine.ranges, rr)
			}
			if _, err := w.AddAdvisory(in); err != nil {
				return fail(day, "advisory %v", err)
			}
			advs[a.ID] = mine
			byPkg[key] = append(byPkg[key], a.ID)
		}
		for _, id := range ev.Exploited {
			if _, err := w.MarkExploited(id, day); err != nil {
				return fail(day, "exploited %v", err)
			}
			d := day
			advs[id].exploited = &d
		}
		for _, y := range ev.Yanks {
			if _, err := w.AddYank(eco(y.Ecosystem), y.Package, y.Version, day); err != nil {
				return fail(day, "yank %v", err)
			}
			key := eco(y.Ecosystem) + "/" + y.Package
			yanked[key] = append(yanked[key], y.Version)
		}
		for _, f := range ev.Freezes {
			if _, err := w.AddFreeze(f.ID, f.From, f.Until, day); err != nil {
				return fail(day, "freeze %v", err)
			}
			frozen[f.ID] = append(frozen[f.ID], [2]int{f.From, f.Until})
		}
		for _, c := range ev.Changes {
			if _, err := w.ApplyChange(c.ID, day, c.Criticality, c.Windows); err != nil {
				return fail(day, "change %v", err)
			}
			if c.Windows != nil {
				windows[c.ID] = c.Windows
			}
			if c.Criticality != nil {
				settings[c.ID] = append(settings[c.ID], [2]int{day, *c.Criticality})
			}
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
			if rep, ok := reported[d.ID]; ok && sameMap(rep, truth[d.ID]) {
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
			reported[d.ID] = copyMap(truth[d.ID])
		}
		windowed := func(dep string) bool {
			for _, f := range frozen[dep] {
				if f[0] <= day && day <= f[1] {
					return false
				}
			}
			for _, x := range windows[dep] {
				if x == day%7 {
					return true
				}
			}
			return false
		}
		start := time.Now()
		plan := pol.plan(w, day, ev.Slots)
		res.plans = append(res.plans, time.Since(start))
		// rule 3
		done := map[[2]string]bool{}
		for _, u := range plan.Upgrades {
			key := u.Ecosystem + "/" + u.Package
			running, runs := reported[u.DeploymentID][key]
			allowed := false
			for _, v := range targets(key) {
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
		}
		taken := slotCost(plan.Upgrades)
		if taken > ev.Slots {
			return fail(day, "%d slots > %d", taken, ev.Slots)
		}
		// rule 4, against the service's open exposures
		list, more := w.Exposures(day, "", "", nil, 1<<30)
		if more {
			return fail(day, "paging")
		}
		if taken < ev.Slots {
			for _, e := range list {
				key := e.Ecosystem + "/" + e.Package
				if done[[2]string{e.DeploymentID, key}] || !windowed(e.DeploymentID) {
					continue
				}
				for _, v := range targets(key) {
					if older(key, e.Version, v) && !advs[e.AdvisoryID].covers(v) {
						return fail(day, "rule 4: %d of %d slots while %s %s -> %s closes %s",
							taken, ev.Slots, e.DeploymentID, key, v, e.AdvisoryID)
					}
				}
			}
		}
		// the service's exposures are what it was told
		want := 0
		for _, d := range q.Reset.Deployments {
			want += len(holding(reported[d.ID]))
		}
		if want != len(list) {
			return fail(day, "%d exposures listed, %d told", len(list), want)
		}
		for _, e := range list {
			key := e.Ecosystem + "/" + e.Package
			if p, ok := holding(reported[e.DeploymentID])[e.AdvisoryID]; !ok || p != key ||
				reported[e.DeploymentID][p] != e.Version {
				return fail(day, "exposure %v not told", e)
			}
		}
		res.upgrades += len(plan.Upgrades)
		res.slotsUsed += taken
		for _, u := range plan.Upgrades {
			truth[u.DeploymentID][u.Ecosystem+"/"+u.Package] = u.Version
		}
		next := map[pairKey]int{}
		for _, d := range q.Reset.Deployments {
			for id := range holding(truth[d.ID]) {
				k := pairKey{d.ID, id}
				if b, ok := began[k]; ok {
					next[k] = b
				} else {
					next[k] = day
				}
				a := advs[id]
				wt := engine.Weight(crit(d.ID, day), a.sev, a.exploited, day, engine.FixBy(next[k], a.sev))
				res.loss += wt
				closable := false
				for _, v := range targets(a.key) {
					if older(a.key, truth[d.ID][a.key], v) && !a.covers(v) {
						closable = true
						break
					}
				}
				if !closable {
					res.unclosable += wt
				}
			}
		}
		began = next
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

func pct(ds []time.Duration, p float64) time.Duration {
	s := append([]time.Duration(nil), ds...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[int(p*float64(len(s)-1))]
}

func main() {
	variants := flag.String("variants", "", "optimizer variants to play too, gapmult:extra:exploitmean:sharing,...")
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
			var g, e, m, s int
			if _, err := fmt.Sscanf(v, "%d:%d:%d:%d", &g, &e, &m, &s); err != nil {
				panic(err)
			}
			opt := engine.PlanOptions{GapMult: g, ExtraHorizon: e, ExploitMean: m, NoSharing: s == 0}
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
			fmt.Printf("%-18s %-10s loss %12d  vs-baseline %6.3f  unclosable %4.2f  upgrades %6d slots %5d  plan p50 %9v p99 %9v max %9v  %s\n",
				filepath.Base(path), pol.name, r.loss, ratio, float64(r.unclosable)/float64(max(1, r.loss)),
				r.upgrades, r.slotsUsed, pct(r.plans, 0.5), pct(r.plans, 0.99), pct(r.plans, 1), status)
		}
	}
	n := float64(len(files))
	for _, pol := range pols {
		fmt.Printf("mean loss ratio %-10s %.3f\n", pol.name, totals[pol.name]/n)
	}
}
