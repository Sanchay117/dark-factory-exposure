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

// PlanOptions tunes the optimizer; DefaultOptions is what Plan uses.
type PlanOptions struct {
	GapMult      int  // waits for the next open day counted in the cost of deferring an upgrade
	ExtraHorizon int  // days added to that wait
	ExploitMean  int  // expected days from publication to exploitation, for likelihood
	NoBundles    bool // never plan sets of upgrades that mend requirements (comparison only)
}

// Bounds on the search for sets of upgrades that mend requirements, per package.
const (
	searchPool    = 30000 // sets tried by all searches of one plan phase
	rule4Search   = 3000  // sets tried per exposure while filling rule 4
	bundleTargets = 4     // blocked targets tried
	bundleBudget  = 100   // sets tried per target
	bundleChoices = 8     // smallest sets compared per target
)

// DefaultOptions are the optimizer settings Plan uses, the best on the bench.
var DefaultOptions = PlanOptions{GapMult: 1, ExtraHorizon: 7, ExploitMean: 10}

// BaselinePlan is the starting policy of stage 3, for comparison. It records nothing.
func (w *World) BaselinePlan(day, slots int) Plan {
	st := newPlanState(w, day, slots)
	var rows []planRow
	for _, r := range w.openRows(day) {
		if len(st.closers(st.dep(r.d), r.e)) > 0 {
			rows = append(rows, r)
		}
	}
	for {
		added := false
		for _, r := range rows {
			c := st.dep(r.d)
			k := r.e.adv.key
			if c.moves[k] != nil {
				continue
			}
			for _, rel := range st.closers(c, r.e) {
				extra := []move{{k, rel}}
				if st.taken+st.cost(extra) <= slots && c.valid(extra) {
					st.add(c, extra)
					added = true
					break
				}
			}
		}
		if added {
			continue
		}
		for _, r := range rows {
			c := st.dep(r.d)
			k := r.e.adv.key
			if c.moves[k] != nil {
				continue
			}
			if set := st.closingSet(c, k, st.closers(c, r.e), true, rule4Search); set != nil {
				st.add(c, set)
				added = true
				break
			}
		}
		if !added {
			break
		}
	}
	return Plan{Day: day, Slots: slots, Upgrades: st.upgrades()}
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
	if a.exploitedBy(sc.day) {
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
// target removes.
type pair struct {
	c      *depCtx
	key    pkgKey
	p      *pkgState
	from   int     // first release index newer than what runs
	gain   []int64 // per release index from `from`; math.MinInt64 for yanked releases
	closes bool    // some unyanked target closes an open exposure
	nOpen  int
}

func (pr *pair) gainOf(r *release) int64 {
	for i := pr.from; i < len(pr.p.rels); i++ {
		if pr.p.rels[i] == r {
			return pr.gain[i-pr.from]
		}
	}
	return math.MinInt64
}

// candidate is a set of upgrades offered to every deployment it suits: one release of one
// package (a group), or a set that mends requirements (a bundle).
type candidate struct {
	sig     string
	moves   []move    // the same releases for every member
	members []*depCtx // deployments it may upgrade
	gains   []int64   // per member, the expected weight removed
	value   int64     // what the members still gain, at the last look
	cost    int
}

type candHeap []*candidate

func (h candHeap) Len() int { return len(h) }
func (h candHeap) Less(i, j int) bool {
	a, b := h[i], h[j]
	pa, pb := priority(a.value, a.cost), priority(b.value, b.cost)
	if pa != pb {
		return pa > pb
	}
	return a.sig < b.sig
}
func (h candHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *candHeap) Push(x any)   { *h = append(*h, x.(*candidate)) }
func (h *candHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

func priority(value int64, cost int) int64 {
	if cost < 1 {
		cost = 1
	}
	return value / int64(cost)
}

// look works out what a candidate is still worth: the members that may still take it, what
// they gain, and the slots it would take.
func (st *planState) look(cd *candidate) ([]int, int64, int) {
	var who []int
	var value int64
	plainSlots := 0
	for i, c := range cd.members {
		if cd.gains[i] <= 0 {
			continue
		}
		free := true
		for _, m := range cd.moves {
			if c.moves[m.key] != nil {
				free = false
				break
			}
		}
		if !free || !c.valid(cd.moves) {
			continue
		}
		who = append(who, i)
		value += cd.gains[i]
	}
	shared := 0
	for _, m := range cd.moves {
		if m.key.eco == Plain {
			plainSlots++
		} else if !st.shared[m.rel] {
			shared++
		}
	}
	return who, value, shared + plainSlots*len(who)
}

// Propose computes the plan for day without recording it.
//
// Each upgrade of a package of a deployment open on day is worth the expected weight it
// removes: the exposures its target closes, less those it would open, over the days until
// the deployment can next be upgraded plus ExtraHorizon. Expected weight counts criticality,
// severity, the x5 once overdue, and the x10 of exploitation, certain once flagged and
// otherwise expected from likelihood.
//
// Candidates are single upgrades that rule 3 allows on their own, offered as one group per
// release to every deployment they suit (a non-plain release shares one slot), and, where a
// fix needs requirements mended, the smallest set of upgrades that mends them, offered to
// every deployment needing the same set. Slots go greedily to the most weight removed per
// slot, rechecking rule 3 against each deployment's upgrades so far. When nothing left
// gains and slots remain, sets that close open exposures are added until rule 4 holds.
// All arithmetic is on integers and ties break on names, so the plan is deterministic.
func (w *World) Propose(day, slots int, opt PlanOptions) Plan {
	st := newPlanState(w, day, slots)
	if slots == 0 {
		return Plan{Day: day, Slots: slots, Upgrades: []Upgrade{}}
	}
	sc := &scorer{day: day, s: survival(opt.ExploitMean)}
	covs := map[pkgKey]*cover{}
	pairs := map[*depCtx]map[pkgKey]*pair{}
	var order []*pair
	var pcs []int64
	var open []bool
	for _, depID := range w.depOrder {
		d := w.deps[depID]
		if !d.available(day) {
			continue
		}
		c := st.dep(d)
		h := max(1, opt.GapMult*nextOpen(d, day)+opt.ExtraHorizon)
		pairs[c] = map[pkgKey]*pair{}
		for _, k := range c.keys {
			p := w.pkgs[k]
			from := p.newerFrom(d.pkgs[k])
			if from >= len(p.rels) {
				continue
			}
			cv := covs[k]
			if cv == nil {
				cv = newCover(p)
				covs[k] = cv
			}
			pcs = append(pcs[:0], cv.freshCosts(sc, d.crit, h)...)
			open = append(open[:0], make([]bool, len(p.advs))...)
			var held int64
			pr := &pair{c: c, key: k, p: p, from: from, gain: make([]int64, len(p.rels)-from)}
			for j, a := range p.advs {
				if e := d.open[a.id]; e != nil {
					pcs[j] = sc.cost(a, d.crit, e.fixBy, h)
					open[j] = true
					held += pcs[j]
					pr.nOpen++
				}
			}
			for i := from; i < len(p.rels); i++ {
				if p.rels[i].yanked {
					pr.gain[i-from] = math.MinInt64
					continue
				}
				var stays int64
				kept := 0
				for _, j := range cv.hits[i] {
					stays += pcs[j]
					if open[j] {
						kept++
					}
				}
				if kept < pr.nOpen {
					pr.closes = true
				}
				pr.gain[i-from] = held - stays
			}
			pairs[c][k] = pr
			order = append(order, pr)
		}
	}

	cands := map[string]*candidate{}
	offer := func(moves []move, c *depCtx, gain int64) {
		if gain <= 0 {
			return
		}
		sig := setKey(moves)
		cd := cands[sig]
		if cd == nil {
			cd = &candidate{sig: sig, moves: moves}
			cands[sig] = cd
		}
		cd.members = append(cd.members, c)
		cd.gains = append(cd.gains, gain)
	}
	setGain := func(c *depCtx, set []move) int64 {
		var gain int64
		for _, m := range set {
			if mp := pairs[c][m.key]; mp != nil {
				if g := mp.gainOf(m.rel); g != math.MinInt64 {
					gain += g
				}
			}
		}
		return gain
	}
	for _, pr := range order {
		bestValid := int64(math.MinInt64)
		type target struct {
			rel  *release
			gain int64
		}
		var blocked []target
		for i := pr.from; i < len(pr.p.rels); i++ {
			g := pr.gain[i-pr.from]
			if g == math.MinInt64 {
				continue
			}
			r := pr.p.rels[i]
			single := []move{{pr.key, r}}
			if pr.c.valid(single) {
				offer(single, pr.c, g)
				if g > bestValid {
					bestValid = g
				}
			} else if g > 0 {
				blocked = append(blocked, target{r, g})
			}
		}
		if opt.NoBundles || !pr.closes {
			continue
		}
		// fixes that need requirements mended: offer, for the best few, the smallest set of
		// upgrades that mends them, the one that removes the most weight
		sort.SliceStable(blocked, func(i, j int) bool { return blocked[i].gain > blocked[j].gain })
		for n, t := range blocked {
			if n == bundleTargets || t.gain <= bestValid {
				break
			}
			var best []move
			bestGain := int64(math.MinInt64)
			for _, set := range st.minimalSets(pr.c, pr.key, t.rel, bundleBudget, bundleChoices) {
				if g := setGain(pr.c, set); g > bestGain {
					best, bestGain = set, g
				}
			}
			if best != nil {
				offer(best, pr.c, bestGain)
			}
		}
	}

	h := &candHeap{}
	for _, sig := range sortedKeys(cands) {
		cd := cands[sig]
		_, cd.value, cd.cost = st.look(cd)
		if cd.value > 0 {
			*h = append(*h, cd)
		}
	}
	heap.Init(h)
	for h.Len() > 0 && st.taken < slots {
		cd := heap.Pop(h).(*candidate)
		who, value, cost := st.look(cd)
		if value <= 0 {
			continue
		}
		if priority(value, cost) < priority(cd.value, cd.cost) {
			cd.value, cd.cost = value, cost
			heap.Push(h, cd)
			continue
		}
		for _, i := range who {
			c := cd.members[i]
			if st.taken+st.cost(cd.moves) > slots {
				break
			}
			if c.valid(cd.moves) {
				st.add(c, cd.moves)
			}
		}
	}

	if st.taken < slots {
		st.left = searchPool
		st.fillRule4(w.openRows(day))
	}
	return Plan{Day: day, Slots: slots, Upgrades: st.upgrades()}
}
