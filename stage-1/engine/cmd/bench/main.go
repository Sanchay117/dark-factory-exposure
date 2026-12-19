// Command bench plays stage-1 quarters (JSON dumps of world_1.make_quarter) against the
// engine in-process, the way world_1.World plays them over HTTP, and prints each policy's
// loss, rule checks and plan latency.
//
//	go run ./engine/cmd/bench quarters/*.json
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
			Package string `json:"package"`
			Version string `json:"version"`
		} `json:"releases"`
		Advisories []struct {
			ID      string `json:"advisory_id"`
			Package string `json:"package"`
			Ranges  []struct {
				Introduced *string `json:"introduced"`
				Fixed      *string `json:"fixed"`
			} `json:"ranges"`
			Severity   int `json:"severity"`
			Likelihood int `json:"likelihood"`
		} `json:"advisories"`
		Exploited []string `json:"exploited"`
		Deploys   []struct {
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

type adv struct {
	pkg       string
	ranges    []engine.Range
	sev       int
	exploited *int
}

func (a *adv) covers(v string) bool {
	pv, _ := engine.ParseVersion(v)
	for _, r := range a.ranges {
		if r.Contains(pv) {
			return true
		}
	}
	return false
}

func older(a, b string) bool {
	va, _ := engine.ParseVersion(a)
	vb, _ := engine.ParseVersion(b)
	return engine.Compare(va, vb) < 0
}

type policy struct {
	name string
	plan func(w *engine.World, day, slots int) engine.Plan
}

type result struct {
	loss       int64
	unclosable int64 // loss on days no released version could have closed the exposure
	plans      []time.Duration
	upgrades   int
	violation  string
}

type pair struct{ dep, adv string }

// play mirrors world_1.World.step for every day of q.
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
	released := map[string]bool{}
	advs := map[string]*adv{}
	byPkg := map[string][]string{}
	began := map[pair]int{}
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
	for day, ev := range q.Days {
		for _, r := range ev.Releases {
			if _, err := w.AddRelease(r.Package, r.Version, day); err != nil {
				return fail(day, "release %v", err)
			}
			releases[r.Package] = append(releases[r.Package], r.Version)
			released[r.Package+" "+r.Version] = true
		}
		for _, a := range ev.Advisories {
			in := engine.Advisory{AdvisoryID: a.ID, Package: a.Package, Severity: a.Severity,
				Likelihood: a.Likelihood, PublishedDay: day}
			mine := &adv{pkg: a.Package, sev: a.Severity}
			for _, r := range a.Ranges {
				in.Ranges = append(in.Ranges, engine.RangeWire{Introduced: r.Introduced, Fixed: r.Fixed})
				rr, _ := engine.ParseRange(r.Introduced, r.Fixed)
				mine.ranges = append(mine.ranges, rr)
			}
			if _, err := w.AddAdvisory(in); err != nil {
				return fail(day, "advisory %v", err)
			}
			advs[a.ID] = mine
			byPkg[a.Package] = append(byPkg[a.Package], a.ID)
		}
		for _, id := range ev.Exploited {
			if _, err := w.MarkExploited(id, day); err != nil {
				return fail(day, "exploited %v", err)
			}
			d := day
			advs[id].exploited = &d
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
			} else {
				settings[c.ID] = append(settings[c.ID], [2]int{day, crit(c.ID, day)})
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
			for _, p := range sortedKeys(truth[d.ID]) {
				pkgs = append(pkgs, engine.PkgVer{Package: p, Version: truth[d.ID][p]})
			}
			if _, err := w.ApplyScan(d.ID, day, pkgs); err != nil {
				return fail(day, "scan %v", err)
			}
			reported[d.ID] = copyMap(truth[d.ID])
		}
		windowed := func(dep string) bool {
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
			key := [2]string{u.DeploymentID, u.Package}
			running, runs := reported[u.DeploymentID][u.Package]
			switch {
			case !windowed(u.DeploymentID):
				return fail(day, "%v outside windows", u)
			case !runs:
				return fail(day, "%v not running", u)
			case !released[u.Package+" "+u.Version] || !older(running, u.Version):
				return fail(day, "%v not a newer release", u)
			case done[key]:
				return fail(day, "%v twice", u)
			}
			done[key] = true
		}
		if len(plan.Upgrades) > ev.Slots {
			return fail(day, "%d upgrades > %d slots", len(plan.Upgrades), ev.Slots)
		}
		// rule 4, against the service's open exposures
		list, more := w.Exposures(day, "", nil, 1<<30)
		if more {
			return fail(day, "paging")
		}
		if len(plan.Upgrades) < ev.Slots {
			for _, e := range list {
				if done[[2]string{e.DeploymentID, e.Package}] || !windowed(e.DeploymentID) {
					continue
				}
				for _, v := range releases[e.Package] {
					if older(e.Version, v) && !advs[e.AdvisoryID].covers(v) {
						return fail(day, "rule 4: %d of %d slots while %s %s -> %s closes %s",
							len(plan.Upgrades), ev.Slots, e.DeploymentID, e.Package, v, e.AdvisoryID)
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
			if p, ok := holding(reported[e.DeploymentID])[e.AdvisoryID]; !ok || p != e.Package ||
				reported[e.DeploymentID][p] != e.Version {
				return fail(day, "exposure %v not told", e)
			}
		}
		res.upgrades += len(plan.Upgrades)
		for _, u := range plan.Upgrades {
			truth[u.DeploymentID][u.Package] = u.Version
		}
		next := map[pair]int{}
		for _, d := range q.Reset.Deployments {
			for id := range holding(truth[d.ID]) {
				k := pair{d.ID, id}
				if b, ok := began[k]; ok {
					next[k] = b
				} else {
					next[k] = day
				}
				a := advs[id]
				wt := engine.Weight(crit(d.ID, day), a.sev, a.exploited, day,
					engine.FixBy(next[k], a.sev))
				res.loss += wt
				closable := false
				for _, v := range releases[a.pkg] {
					if older(truth[d.ID][a.pkg], v) && !a.covers(v) {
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
	variants := flag.String("variants", "", "optimizer variants to play too, gapmult:extra:proactive:exploitmean,...")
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
		// each variant is gapmult:extra:proactive:exploitmean, e.g. 1:7:0:10
		for _, v := range strings.Split(*variants, ",") {
			var g, e, p, m int
			if _, err := fmt.Sscanf(v, "%d:%d:%d:%d", &g, &e, &p, &m); err != nil {
				panic(err)
			}
			opt := engine.PlanOptions{GapMult: g, ExtraHorizon: e, Proactive: p == 1, ExploitMean: m}
			pols = append(pols, policy{v, func(w *engine.World, d, s int) engine.Plan {
				return w.Propose(d, s, opt)
			}})
		}
	}
	totals := map[string]float64{}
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
			fmt.Printf("%-22s %-13s loss %12d  vs-baseline %6.3f  unclosable %4.2f  upgrades %5d  plan p50 %8v p99 %8v max %8v  %s\n",
				filepath.Base(path), pol.name, r.loss, ratio, float64(r.unclosable)/float64(r.loss), r.upgrades,
				pct(r.plans, 0.5), pct(r.plans, 0.99), pct(r.plans, 1), status)
		}
	}
	n := float64(len(flag.Args()))
	for _, pol := range pols {
		fmt.Printf("mean loss ratio %-13s %.3f\n", pol.name, totals[pol.name]/n)
	}
}
