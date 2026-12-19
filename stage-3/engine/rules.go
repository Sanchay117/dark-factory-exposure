package engine

import (
	"sort"
	"strings"
)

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

// depCtx caches, for one deployment during one plan, what it runs and who requires what.
type depCtx struct {
	d     *deployment
	keys  []pkgKey             // what it runs, in package order
	cur   map[pkgKey]*release  // the release of each package it runs
	users map[pkgKey][]userReq // package -> the requirements on it of packages it runs
	moves map[pkgKey]*release  // the plan's upgrades of it so far
	// sets the depth-first search grew to the end without a solution since moves changed
	failed map[string]bool
}

type userReq struct {
	holder pkgKey
	q      req
}

// move is one upgrade: a package of a deployment to a release.
type move struct {
	key pkgKey
	rel *release
}

// planState is a plan being built: the upgrades per deployment and the slots they take.
type planState struct {
	w      *World
	day    int
	slots  int
	taken  int
	ctx    map[string]*depCtx
	shared map[*release]bool // non-plain releases holding a slot
	left   int               // sets the searches may still try (a count, so plans stay deterministic)
}

func newPlanState(w *World, day, slots int) *planState {
	return &planState{w: w, day: day, slots: slots, ctx: map[string]*depCtx{}, shared: map[*release]bool{},
		left: searchPool}
}

func (st *planState) dep(d *deployment) *depCtx {
	c := st.ctx[d.id]
	if c != nil {
		return c
	}
	c = &depCtx{d: d, keys: sortedPkgKeys(d.pkgs), cur: map[pkgKey]*release{},
		users: map[pkgKey][]userReq{}, moves: map[pkgKey]*release{}, failed: map[string]bool{}}
	for _, k := range c.keys {
		r := st.w.releaseOf(k, d.pkgs[k])
		c.cur[k] = r
		if r != nil {
			for _, q := range r.reqs {
				c.users[q.key] = append(c.users[q.key], userReq{k, q})
			}
		}
	}
	st.ctx[d.id] = c
	return c
}

// version is what the deployment runs of k once moves and extra are carried out.
func (c *depCtx) version(k pkgKey, extra []move) (Version, bool) {
	for _, m := range extra {
		if m.key == k {
			return m.rel.v, true
		}
	}
	if r := c.moves[k]; r != nil {
		return r.v, true
	}
	v, ok := c.d.pkgs[k]
	return v, ok
}

func (c *depCtx) moved(k pkgKey, extra []move) *release {
	for _, m := range extra {
		if m.key == k {
			return m.rel
		}
	}
	return c.moves[k]
}

// valid reports whether the deployment's upgrades so far plus extra leave every requirement
// on or of an upgraded package holding (rule 3, stage 3).
func (c *depCtx) valid(extra []move) bool {
	check := func(k pkgKey) bool {
		rel := c.moved(k, extra)
		for _, q := range rel.reqs {
			v, runs := c.version(q.key, extra)
			if !runs || !q.rng.Contains(v) {
				return false
			}
		}
		for _, u := range c.users[k] {
			if c.moved(u.holder, extra) != nil {
				continue // the holder's new release is checked on its own
			}
			v, _ := c.version(k, extra)
			if !u.q.rng.Contains(v) {
				return false
			}
		}
		return true
	}
	for _, m := range extra {
		if !check(m.key) {
			return false
		}
	}
	for k := range c.moves {
		if !check(k) {
			return false
		}
	}
	return true
}

// broken is a requirement on or of a moved package that fails once the deployment's
// upgrades plus extra are carried out; ok is false when there is none. It looks at moved
// packages in package order: first what each requires, then what requires it. Any broken
// requirement serves the searches, since every set that rule 3 allows mends each of them.
func (c *depCtx) broken(extra []move) (holder, dep pkgKey, rng Range, ok bool) {
	for _, k := range c.keys {
		rel := c.moved(k, extra)
		if rel == nil {
			continue
		}
		for _, q := range rel.reqs {
			if v, runs := c.version(q.key, extra); !runs || !q.rng.Contains(v) {
				return k, q.key, q.rng, true
			}
		}
		v := rel.v
		for _, u := range c.users[k] {
			if c.moved(u.holder, extra) == nil && !u.q.rng.Contains(v) {
				return u.holder, k, u.q.rng, true
			}
		}
	}
	return pkgKey{}, pkgKey{}, Range{}, false
}

// cost is the slots extra adds to the plan.
func (st *planState) cost(extra []move) int {
	n := 0
	for i, m := range extra {
		if m.key.eco == Plain {
			n++
			continue
		}
		if st.shared[m.rel] {
			continue
		}
		dup := false
		for _, o := range extra[:i] {
			if o.rel == m.rel {
				dup = true
			}
		}
		if !dup {
			n++
		}
	}
	return n
}

// add puts extra on the deployment's upgrades; the caller has checked rule 3.
func (st *planState) add(c *depCtx, extra []move) {
	c.failed = map[string]bool{}
	st.taken += st.cost(extra)
	for _, m := range extra {
		c.moves[m.key] = m.rel
		if m.key.eco != Plain {
			st.shared[m.rel] = true
		}
	}
}

// newer lists the unyanked releases of k newer than what the deployment runs, oldest first,
// when it runs k and the plan does not upgrade it yet.
func (st *planState) newer(c *depCtx, k pkgKey) []*release {
	v, runs := c.d.pkgs[k]
	if !runs || c.moves[k] != nil {
		return nil
	}
	p := st.w.pkgs[k]
	var out []*release
	for i := p.newerFrom(v); i < len(p.rels); i++ {
		if !p.rels[i].yanked {
			out = append(out, p.rels[i])
		}
	}
	return out
}

func setKey(extra []move) string {
	parts := make([]string, len(extra))
	for i, m := range extra {
		parts[i] = m.key.eco + "/" + m.key.name + "@" + m.rel.v.text
	}
	sort.Strings(parts)
	return strings.Join(parts, " ")
}

func with(extra []move, m move) []move {
	return append(append(make([]move, 0, len(extra)+1), extra...), m)
}

// closingSet finds upgrades of one deployment that rule 3 lets join the plan together and
// that move k to one of targets (rule 4, stage 3). A broken requirement is mended by moving
// the required package into its range or the requiring one to any newer release, each
// package at most once. With fewest it searches breadth first and returns a set with the
// fewest upgrades; otherwise depth first. budget bounds the sets tried (0: none).
func (st *planState) closingSet(c *depCtx, k pkgKey, targets []*release, fewest bool, budget int) []move {
	seen := map[string]bool{}
	tried := 0
	expand := func(extra []move) (sets [][]move, done []move, stop bool) {
		key := setKey(extra)
		if seen[key] {
			return nil, nil, false
		}
		seen[key] = true
		tried++
		st.left--
		if (budget > 0 && tried > budget) || st.left < 0 {
			return nil, nil, true
		}
		if st.taken+st.cost(extra) > st.slots {
			return nil, nil, false
		}
		holder, dep, rng, bad := c.broken(extra)
		if !bad {
			return nil, extra, false
		}
		in := func(p pkgKey) bool {
			for _, m := range extra {
				if m.key == p {
					return true
				}
			}
			return false
		}
		if !in(dep) {
			for _, r := range st.newer(c, dep) {
				if rng.Contains(r.v) {
					sets = append(sets, with(extra, move{dep, r}))
				}
			}
		}
		if !in(holder) {
			for _, r := range st.newer(c, holder) {
				sets = append(sets, with(extra, move{holder, r}))
			}
		}
		return sets, nil, false
	}
	if fewest {
		var level [][]move
		for _, t := range targets {
			level = append(level, []move{{k, t}})
		}
		for len(level) > 0 {
			var next [][]move
			for _, extra := range level {
				sets, found, stop := expand(extra)
				if found != nil {
					return found
				}
				if stop {
					return nil
				}
				next = append(next, sets...)
			}
			level = next
		}
		return nil
	}
	var search func(extra []move) ([]move, bool)
	search = func(extra []move) ([]move, bool) {
		key := setKey(extra)
		if c.failed[key] {
			return nil, false
		}
		sets, found, stop := expand(extra)
		if found != nil || stop {
			return found, stop
		}
		for _, s := range sets {
			if f, stop := search(s); f != nil || stop {
				return f, stop
			}
		}
		// searched to the end: no set grows from here while this deployment's upgrades stay
		// as they are, as slots only fill
		c.failed[key] = true
		return nil, false
	}
	for _, t := range targets {
		if f, stop := search([]move{{k, t}}); f != nil || stop {
			return f
		}
	}
	return nil
}

// minimalSets returns the sets with the fewest upgrades that move k to target and that rule
// 3 lets join the plan together, at most limit of them, trying at most budget sets.
func (st *planState) minimalSets(c *depCtx, k pkgKey, target *release, budget, limit int) [][]move {
	seen := map[string]bool{}
	level := [][]move{{{k, target}}}
	tried := 0
	for len(level) > 0 {
		var next, found [][]move
		for _, extra := range level {
			key := setKey(extra)
			if seen[key] {
				continue
			}
			seen[key] = true
			st.left--
			if tried++; tried > budget || st.left < 0 {
				return found
			}
			if st.taken+st.cost(extra) > st.slots {
				continue
			}
			holder, dep, rng, bad := c.broken(extra)
			if !bad {
				if found = append(found, extra); len(found) >= limit {
					return found
				}
				continue
			}
			in := func(p pkgKey) bool {
				for _, m := range extra {
					if m.key == p {
						return true
					}
				}
				return false
			}
			if !in(dep) {
				for _, r := range st.newer(c, dep) {
					if rng.Contains(r.v) {
						next = append(next, with(extra, move{dep, r}))
					}
				}
			}
			if !in(holder) {
				for _, r := range st.newer(c, holder) {
					next = append(next, with(extra, move{holder, r}))
				}
			}
		}
		if len(found) > 0 {
			return found
		}
		level = next
	}
	return nil
}

// closers are the unyanked releases newer than what runs that lie outside e's advisory.
func (st *planState) closers(c *depCtx, e *exposure) []*release {
	var out []*release
	for _, r := range st.newer(c, e.adv.key) {
		if !e.adv.covers(r.v) {
			out = append(out, r)
		}
	}
	return out
}

// upgrades lists the plan, by deployment then package.
func (st *planState) upgrades() []Upgrade {
	out := []Upgrade{}
	ids := make([]string, 0, len(st.ctx))
	for id, c := range st.ctx {
		if len(c.moves) > 0 {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		c := st.ctx[id]
		keys := make([]pkgKey, 0, len(c.moves))
		for k := range c.moves {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i].less(keys[j]) })
		for _, k := range keys {
			out = append(out, Upgrade{id, k.eco, k.name, c.moves[k].v.text})
		}
	}
	return out
}

// fillRule4 adds, while slots remain, sets of upgrades that close open exposures until no
// set of one deployment that rule 3 allows would close one (rule 4, stage 3). rows are the
// exposures to try, most urgent first.
func (st *planState) fillRule4(rows []planRow) {
	for st.taken < st.slots {
		added := false
		for _, r := range rows {
			if st.taken >= st.slots {
				return
			}
			c := st.dep(r.d)
			if c.moves[r.e.adv.key] != nil {
				continue
			}
			targets := st.closers(c, r.e)
			if len(targets) == 0 {
				continue
			}
			// newest first: the most likely to stay clear of later advisories
			for i, j := 0, len(targets)-1; i < j; i, j = i+1, j-1 {
				targets[i], targets[j] = targets[j], targets[i]
			}
			if set := st.closingSet(c, r.e.adv.key, targets, false, rule4Search); set != nil {
				st.add(c, set)
				added = true
			}
		}
		if !added {
			return
		}
	}
}

type planRow struct {
	weight int64
	d      *deployment
	e      *exposure
}

// openRows lists the open exposures of deployments a plan for day may upgrade, heaviest
// first, then by deployment and advisory.
func (w *World) openRows(day int) []planRow {
	var rows []planRow
	for _, id := range w.depOrder {
		d := w.deps[id]
		if !d.available(day) {
			continue
		}
		for _, e := range d.open {
			rows = append(rows, planRow{Weight(d.crit, e.adv.sev, e.adv.exploited, day, e.fixBy), d, e})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.weight != b.weight {
			return a.weight > b.weight
		}
		if a.d.id != b.d.id {
			return a.d.id < b.d.id
		}
		return a.e.adv.id < b.e.adv.id
	})
	return rows
}
