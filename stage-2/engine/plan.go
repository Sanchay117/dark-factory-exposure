package engine

import (
	"math"
	"sort"
)

// Plan makes, records and returns the plan for day: see Propose. A day planned before is
// already_planned.
func (w *World) Plan(day, slots int) (Plan, *Err) {
	if day < 0 {
		return Plan{}, invalid("bad day")
	}
	if slots < 0 || slots > MaxSlots {
		return Plan{}, invalid("slots out of range")
	}
	if _, done := w.plans[day]; done {
		return Plan{}, &Err{CodeAlreadyPlanned, "the day already has a plan"}
	}
	p := w.Propose(day, slots, DefaultOptions)
	w.plans[day] = p
	w.planDays = append(w.planDays, day)
	return copyPlan(p), nil
}

// PlanOptions tunes the optimizer; DefaultOptions is what Plan uses.
type PlanOptions struct {
	GapMult      int  // next-window waits counted in the cost of deferring an upgrade
	ExtraHorizon int  // days added to that wait
	Proactive    bool // spend otherwise unused slots moving pairs to their newest clean release
	ExploitMean  int  // expected days from publication to exploitation, for likelihood
}

// DefaultOptions are the optimizer settings Plan uses, the best on the stage-1 bench.
var DefaultOptions = PlanOptions{GapMult: 1, ExtraHorizon: 7, ExploitMean: 10}

// BaselinePlan is the starting policy of spec §14, for comparison. It records nothing.
func (w *World) BaselinePlan(day, slots int) Plan {
	type row struct {
		weight       int64
		dep, adv     string
		pkg, version string
	}
	var rows []row
	for _, depID := range w.depOrder {
		d := w.deps[depID]
		if !inWindow(d.winMask, day) {
			continue
		}
		for advID, e := range d.open {
			p := w.pkgs[e.pkg]
			for i := p.newerFrom(e.version); i < len(p.versions); i++ {
				if !e.adv.covers(p.versions[i]) {
					rows = append(rows, row{Weight(d.crit, e.adv.sev, e.adv.exploited, day, e.fixBy),
						depID, advID, e.pkg, p.versions[i].String()})
					break
				}
			}
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.weight != b.weight {
			return a.weight > b.weight
		}
		if a.dep != b.dep {
			return a.dep < b.dep
		}
		return a.adv < b.adv
	})
	plan := Plan{Day: day, Slots: slots, Upgrades: []Upgrade{}}
	done := map[[2]string]bool{}
	for _, r := range rows {
		if len(plan.Upgrades) >= slots {
			break
		}
		if done[[2]string{r.dep, r.pkg}] {
			continue
		}
		done[[2]string{r.dep, r.pkg}] = true
		plan.Upgrades = append(plan.Upgrades, Upgrade{r.dep, r.pkg, r.version})
	}
	return plan
}

// survival[k] is 1e6 x P(an exploitation, when it comes, comes more than k days after
// publication), for an exponential delay of the given mean.
func survival(mean int) []int64 {
	if mean < 1 {
		mean = 1
	}
	n := 40 * mean
	s := make([]int64, n+1)
	for k := 0; k <= n; k++ {
		s[k] = int64(math.Round(1e6 * math.Exp(-float64(k)/float64(mean))))
	}
	return s
}

type scorer struct {
	day int
	s   []int64
}

func (sc *scorer) surv(k int) int64 {
	if k < 0 {
		k = 0
	}
	if k >= len(sc.s) {
		return 0
	}
	return sc.s[k]
}

// expected is 1000 x the expected weight on day t of an exposure to a with fix-by day fixBy
// at criticality crit, given what is known on sc.day: an advisory not yet flagged is
// exploited later with its likelihood, conditioned on not having been so far.
func (sc *scorer) expected(a *advisory, crit, fixBy, t int) int64 {
	var mult int64 // x1000
	if a.exploited != nil && *a.exploited <= sc.day {
		mult = 10000
	} else {
		sd, st := sc.surv(sc.day-a.pub), sc.surv(t-a.pub)
		den := int64(1000-a.lik)*1_000_000 + int64(a.lik)*sd
		var q int64
		if den > 0 && st < sd {
			q = int64(a.lik) * (sd - st) * 1000 / den
		}
		mult = 1000 + 9*q
	}
	w := int64(crit) * int64(a.sev) * mult
	if t > fixBy {
		w *= 5
	}
	return w
}

// cost is the expected weight an exposure carries over days day..day+h-1.
func (sc *scorer) cost(a *advisory, crit, fixBy, h int) int64 {
	var sum int64
	for t := sc.day; t < sc.day+h; t++ {
		sum += sc.expected(a, crit, fixBy, t)
	}
	return sum
}

// nextWindow is the number of days from day to the deployment's next window after it.
func nextWindow(mask uint8, day int) int {
	for k := 1; k <= 7; k++ {
		if inWindow(mask, day+k) {
			return k
		}
	}
	return 7
}

// cover holds, for one package, the advisories containing each released version and the
// cost of a fresh exposure to each advisory, per (criticality, horizon).
type cover struct {
	p     *pkgState
	hits  [][]int32 // per version index: indices into p.advs
	fresh map[[2]int][]int64
}

func newCover(p *pkgState) *cover {
	c := &cover{p: p, hits: make([][]int32, len(p.versions)), fresh: map[[2]int][]int64{}}
	for j, a := range p.advs {
		for i, v := range p.versions {
			if a.covers(v) {
				c.hits[i] = append(c.hits[i], int32(j))
			}
		}
	}
	return c
}

func (c *cover) freshCosts(sc *scorer, crit, h int) []int64 {
	k := [2]int{crit, h}
	if v, ok := c.fresh[k]; ok {
		return v
	}
	v := make([]int64, len(c.p.advs))
	for j, a := range c.p.advs {
		v[j] = sc.cost(a, crit, FixBy(sc.day, a.sev), h)
	}
	c.fresh[k] = v
	return v
}

type candidate struct {
	class   int   // 0: removes weight, 1: rule-4 pair without net gain, 2: proactive
	score   int64 // higher first within a class
	dep     string
	pkg     string
	version string
}

// Propose computes the plan for day without recording it.
//
// Every (deployment, package) pair of a deployment in its window can take one upgrade. For
// each pair the target is the released newer version that removes the most expected weight,
// counting the exposures it closes and any it would open, over the days until the
// deployment's next window plus ExtraHorizon (what deferring costs); ties go to the newer
// release. Expected weight counts criticality, severity, the x5 once overdue, and the x10 of
// exploitation, certain once flagged and otherwise expected from the advisory's likelihood.
// Pairs that remove weight go first, most first; then pairs rule 4 still requires; then,
// with Proactive, moves to the newest clean release. Ties go to the lower deployment_id,
// then package. All arithmetic is on integers, so the plan is deterministic.
func (w *World) Propose(day, slots int, opt PlanOptions) Plan {
	plan := Plan{Day: day, Slots: slots, Upgrades: []Upgrade{}}
	if slots == 0 {
		return plan
	}
	sc := &scorer{day: day, s: survival(opt.ExploitMean)}
	covs := map[string]*cover{}
	var cands []candidate
	var pc []int64
	var open []bool
	for _, depID := range w.depOrder {
		d := w.deps[depID]
		if !inWindow(d.winMask, day) {
			continue
		}
		h := max(1, opt.GapMult*nextWindow(d.winMask, day)+opt.ExtraHorizon)
		for _, name := range sortedKeys(d.pkgs) {
			p := w.pkgs[name]
			from := p.newerFrom(d.pkgs[name])
			if from >= len(p.versions) {
				continue
			}
			c := covs[name]
			if c == nil {
				c = newCover(p)
				covs[name] = c
			}
			pc = append(pc[:0], c.freshCosts(sc, d.crit, h)...)
			open = append(open[:0], make([]bool, len(p.advs))...)
			var held int64
			nOpen := 0
			for j, a := range p.advs {
				if e := d.open[a.id]; e != nil {
					pc[j] = sc.cost(a, d.crit, e.fixBy, h)
					open[j] = true
					held += pc[j]
					nOpen++
				}
			}
			bestGain, best, closes := int64(math.MinInt64), -1, false
			for i := from; i < len(p.versions); i++ {
				var stays int64
				kept := 0
				for _, j := range c.hits[i] {
					stays += pc[j]
					if open[j] {
						kept++
					}
				}
				if kept < nOpen {
					closes = true
				}
				if gain := held - stays; gain >= bestGain { // ties go to the newer release
					bestGain, best = gain, i
				}
			}
			cand := candidate{dep: depID, pkg: name, version: p.versions[best].String(), score: bestGain}
			switch {
			case closes && bestGain > 0:
				cand.class = 0
			case closes:
				cand.class = 1
			case opt.Proactive && nOpen == 0 && len(c.hits[len(p.versions)-1]) == 0:
				newest := len(p.versions) - 1
				cand.class, cand.version = 2, p.versions[newest].String()
				cand.score = int64(d.crit) * int64(len(p.advs)+1) * int64(newest-from+1)
			default:
				continue
			}
			cands = append(cands, cand)
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.class != b.class {
			return a.class < b.class
		}
		if a.score != b.score {
			return a.score > b.score
		}
		if a.dep != b.dep {
			return a.dep < b.dep
		}
		return a.pkg < b.pkg
	})
	if len(cands) > slots {
		cands = cands[:slots]
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].dep != cands[j].dep {
			return cands[i].dep < cands[j].dep
		}
		return cands[i].pkg < cands[j].pkg
	})
	for _, c := range cands {
		plan.Upgrades = append(plan.Upgrades, Upgrade{c.dep, c.pkg, c.version})
	}
	return plan
}
