package engine

import (
	"container/heap"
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

// SlotsTaken counts the slots upgrades take (stage 2, Plans): a plain upgrade takes its
// own; the upgrades of one package of another ecosystem to the same version share one.
// Upgrades with versions that do not parse count one each.
func SlotsTaken(ups []Upgrade) int {
	n := 0
	groups := map[pkgKey][]Version{}
	for _, u := range ups {
		v, ok := ParseVersion(u.Ecosystem, u.Version)
		if u.Ecosystem == Plain || !ok {
			n++
			continue
		}
		k := pkgKey{u.Ecosystem, u.Package}
		seen := false
		for _, o := range groups[k] {
			if Same(o, v) {
				seen = true
				break
			}
		}
		if !seen {
			groups[k] = append(groups[k], v)
			n++
		}
	}
	return n
}

// PlanOptions tunes the optimizer; DefaultOptions is what Plan uses.
type PlanOptions struct {
	GapMult      int  // waits for the next open day counted in the cost of deferring an upgrade
	ExtraHorizon int  // days added to that wait
	ExploitMean  int  // expected days from publication to exploitation, for likelihood
	NoSharing    bool // plan as if no upgrades shared a slot (for comparison only)
}

// DefaultOptions are the optimizer settings Plan uses, the best on the bench.
var DefaultOptions = PlanOptions{GapMult: 1, ExtraHorizon: 7, ExploitMean: 10}

// BaselinePlan is the starting policy of stage 2 (§14 with ecosystems, shared slots,
// freezes and yanks), for comparison. It records nothing.
func (w *World) BaselinePlan(day, slots int) Plan {
	type row struct {
		weight int64
		dep    *deployment
		e      *exposure
	}
	var rows []row
	for _, depID := range w.depOrder {
		d := w.deps[depID]
		if !d.available(day) {
			continue
		}
		for _, e := range d.open {
			p := w.pkgs[e.adv.key]
			for i := p.newerFrom(e.version); i < len(p.rels); i++ {
				if !p.rels[i].yanked && !e.adv.covers(p.rels[i].v) {
					rows = append(rows, row{Weight(d.crit, e.adv.sev, e.adv.exploited, day, e.fixBy), d, e})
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
		if a.dep.id != b.dep.id {
			return a.dep.id < b.dep.id
		}
		return a.e.adv.id < b.e.adv.id
	})
	plan := Plan{Day: day, Slots: slots, Upgrades: []Upgrade{}}
	done := map[string]map[pkgKey]bool{}
	shared := map[*release]bool{} // non-plain releases already in the plan
	taken := 0
	for _, r := range rows {
		k := r.e.adv.key
		if done[r.dep.id][k] {
			continue
		}
		p := w.pkgs[k]
		for i := p.newerFrom(r.e.version); i < len(p.rels); i++ {
			rel := p.rels[i]
			if rel.yanked || r.e.adv.covers(rel.v) {
				continue
			}
			cost := 1
			if k.eco != Plain && shared[rel] {
				cost = 0
			}
			if taken+cost > slots {
				continue
			}
			taken += cost
			if k.eco != Plain {
				shared[rel] = true
			}
			if done[r.dep.id] == nil {
				done[r.dep.id] = map[pkgKey]bool{}
			}
			done[r.dep.id][k] = true
			plan.Upgrades = append(plan.Upgrades, Upgrade{r.dep.id, k.eco, k.name, rel.v.text})
			break
		}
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

// nextOpen is the number of days from day to the deployment's next day in its windows and
// not frozen, at most 60.
func nextOpen(d *deployment, day int) int {
	for k := 1; k < 60; k++ {
		if d.available(day + k) {
			return k
		}
	}
	return 60
}

// cover holds, for one package, the advisories containing each release and the cost of a
// fresh exposure to each advisory, per (criticality, horizon).
type cover struct {
	p     *pkgState
	hits  [][]int32 // per release index: indices into p.advs
	fresh map[[2]int][]int64
}

func newCover(p *pkgState) *cover {
	c := &cover{p: p, hits: make([][]int32, len(p.rels)), fresh: map[[2]int][]int64{}}
	for j, a := range p.advs {
		for i, r := range p.rels {
			if a.covers(r.v) {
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

// pair is one (deployment, package) a plan may upgrade, with the expected weight each
// allowed target removes.
type pair struct {
	dep      *deployment
	key      pkgKey
	from     int     // first release index newer than what runs
	gain     []int64 // per release index from `from`; math.MinInt64 for yanked releases
	closes   bool    // some allowed target closes an open exposure (rule 4)
	best     int     // release index of the largest gain, newest on ties
	assigned int     // release index planned, or -1
}

func (p *pair) bestGain() int64 { return p.gain[p.best-p.from] }

// item is a heap entry: a group (non-plain package, release) or a single plain pair.
type item struct {
	value int64
	key   pkgKey
	rel   int   // release index
	pr    *pair // plain pairs only
	depID string
}

type itemHeap []item

func (h itemHeap) Len() int { return len(h) }
func (h itemHeap) Less(i, j int) bool {
	a, b := h[i], h[j]
	if a.value != b.value {
		return a.value > b.value
	}
	if a.key != b.key {
		return a.key.less(b.key)
	}
	if a.rel != b.rel {
		return a.rel > b.rel
	}
	return a.depID < b.depID
}
func (h itemHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *itemHeap) Push(x any)   { *h = append(*h, x.(item)) }
func (h *itemHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

// Propose computes the plan for day without recording it.
//
// Every package of a deployment that is in its windows and not frozen on day can take one
// upgrade to a released, unyanked, newer version. Each such (deployment, package, target)
// is worth the expected weight it removes: the exposures the target closes, less those it
// would open, over the days until the deployment can next be upgraded plus ExtraHorizon
// (what deferring costs). Expected weight counts criticality, severity, the x5 once overdue,
// and the x10 of exploitation, certain once flagged and otherwise expected from likelihood.
//
// Slots then go greedily to the best value per slot: a plain upgrade takes a slot alone;
// a slot for a release of another ecosystem moves every deployment that gains from it. When
// nothing left gains and slots remain, every pair rule 4 still requires is added at its
// best target, sharing a slot already taken where it can. All arithmetic is on integers
// and ties break on names, so the plan is deterministic.
func (w *World) Propose(day, slots int, opt PlanOptions) Plan {
	plan := Plan{Day: day, Slots: slots, Upgrades: []Upgrade{}}
	if slots == 0 {
		return plan
	}
	sc := &scorer{day: day, s: survival(opt.ExploitMean)}
	covs := map[pkgKey]*cover{}
	byKey := map[pkgKey][]*pair{}
	var pairs []*pair
	var pc []int64
	var open []bool
	for _, depID := range w.depOrder {
		d := w.deps[depID]
		if !d.available(day) {
			continue
		}
		h := max(1, opt.GapMult*nextOpen(d, day)+opt.ExtraHorizon)
		for _, k := range sortedPkgKeys(d.pkgs) {
			p := w.pkgs[k]
			from := p.newerFrom(d.pkgs[k])
			if from >= len(p.rels) {
				continue
			}
			c := covs[k]
			if c == nil {
				c = newCover(p)
				covs[k] = c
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
			pr := &pair{dep: d, key: k, from: from, gain: make([]int64, len(p.rels)-from), best: -1, assigned: -1}
			bestGain := int64(math.MinInt64)
			for i := from; i < len(p.rels); i++ {
				if p.rels[i].yanked {
					pr.gain[i-from] = math.MinInt64
					continue
				}
				var stays int64
				kept := 0
				for _, j := range c.hits[i] {
					stays += pc[j]
					if open[j] {
						kept++
					}
				}
				if kept < nOpen {
					pr.closes = true
				}
				g := held - stays
				pr.gain[i-from] = g
				if g >= bestGain { // ties go to the newer release
					bestGain, pr.best = g, i
				}
			}
			if pr.best < 0 {
				continue // every newer release is yanked
			}
			pairs = append(pairs, pr)
			byKey[k] = append(byKey[k], pr)
		}
	}

	taken := 0
	chosen := map[pkgKey]map[int]bool{} // non-plain releases holding a slot
	assign := func(pr *pair, rel int) {
		pr.assigned = rel
		if pr.key.eco != Plain {
			if chosen[pr.key] == nil {
				chosen[pr.key] = map[int]bool{}
			}
			if !chosen[pr.key][rel] {
				chosen[pr.key][rel] = true
				taken++
			}
		} else {
			taken++
		}
	}
	groupValue := func(k pkgKey, rel int) int64 {
		var v int64
		for _, pr := range byKey[k] {
			if pr.assigned < 0 && rel >= pr.from {
				if g := pr.gain[rel-pr.from]; g > 0 {
					v += g
				}
			}
		}
		return v
	}

	h := &itemHeap{}
	for _, pr := range pairs {
		if pr.key.eco == Plain || opt.NoSharing {
			if pr.closes && pr.bestGain() > 0 {
				*h = append(*h, item{value: pr.bestGain(), key: pr.key, rel: pr.best, pr: pr, depID: pr.dep.id})
			}
		}
	}
	if !opt.NoSharing {
		for _, k := range sortedGroupKeys(byKey) {
			rels := w.pkgs[k].rels
			for i := range rels {
				if v := groupValue(k, i); v > 0 {
					*h = append(*h, item{value: v, key: k, rel: i})
				}
			}
		}
	}
	heap.Init(h)
	for h.Len() > 0 && taken < slots {
		it := heap.Pop(h).(item)
		if it.pr != nil {
			if it.pr.assigned < 0 {
				assign(it.pr, it.rel)
			}
			continue
		}
		v := groupValue(it.key, it.rel)
		if v <= 0 {
			continue
		}
		if v < it.value {
			it.value = v
			heap.Push(h, it)
			continue
		}
		for _, pr := range byKey[it.key] {
			if pr.assigned < 0 && it.rel >= pr.from && pr.gain[it.rel-pr.from] > 0 {
				assign(pr, it.rel)
			}
		}
	}

	// Rule 4: while slots remain, every pair that could close an open exposure gets an
	// upgrade, at its best target, sharing a slot already taken when that is as good.
	if taken < slots {
		var rest []*pair
		for _, pr := range pairs {
			if pr.assigned < 0 && pr.closes {
				rest = append(rest, pr)
			}
		}
		sort.SliceStable(rest, func(i, j int) bool {
			a, b := rest[i], rest[j]
			if a.bestGain() != b.bestGain() {
				return a.bestGain() > b.bestGain()
			}
			if a.dep.id != b.dep.id {
				return a.dep.id < b.dep.id
			}
			return a.key.less(b.key)
		})
		for _, pr := range rest {
			if taken >= slots {
				break
			}
			target := pr.best
			for rel := range chosen[pr.key] {
				if rel >= pr.from && pr.gain[rel-pr.from] != math.MinInt64 &&
					(pr.gain[rel-pr.from] > pr.gain[target-pr.from] ||
						pr.gain[rel-pr.from] == pr.gain[target-pr.from] && rel > target) {
					target = rel
				}
			}
			assign(pr, target)
		}
	}

	var ups []*pair
	for _, pr := range pairs {
		if pr.assigned >= 0 {
			ups = append(ups, pr)
		}
	}
	sort.Slice(ups, func(i, j int) bool {
		if ups[i].dep.id != ups[j].dep.id {
			return ups[i].dep.id < ups[j].dep.id
		}
		return ups[i].key.less(ups[j].key)
	})
	for _, pr := range ups {
		plan.Upgrades = append(plan.Upgrades, Upgrade{pr.dep.id, pr.key.eco, pr.key.name,
			w.pkgs[pr.key].rels[pr.assigned].v.text})
	}
	return plan
}

func sortedGroupKeys(m map[pkgKey][]*pair) []pkgKey {
	keys := make([]pkgKey, 0, len(m))
	for k := range m {
		if k.eco != Plain {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].less(keys[j]) })
	return keys
}
