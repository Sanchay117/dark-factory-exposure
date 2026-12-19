package engine

import (
	"sort"
)

// pkgKey is a package in its ecosystem.
type pkgKey struct{ eco, name string }

func (k pkgKey) less(o pkgKey) bool {
	if k.eco != o.eco {
		return k.eco < o.eco
	}
	return k.name < o.name
}

// setting is a deployment's criticality and windows from day on.
type setting struct {
	day     int
	crit    int
	windows []int // as given
	mask    uint8
}

// scanRec is what a scan on day reported; pkgs is never changed after it is recorded.
type scanRec struct {
	day  int
	pkgs map[pkgKey]Version
}

type deployment struct {
	id, team string
	crit     int
	windows  []int
	winMask  uint8
	pkgs     map[pkgKey]Version // what the latest scan reported, as written
	lastScan *int
	open     map[string]*exposure // advisory id -> open exposure
	freezes  [][2]int             // [from, until]
	settings []setting            // every criticality and windows, oldest first
	scans    []scanRec            // every scan, oldest first
	hist     []*exposure          // every exposure ever opened, oldest first
}

func (d *deployment) frozen(day int) bool {
	for _, f := range d.freezes {
		if f[0] <= day && day <= f[1] {
			return true
		}
	}
	return false
}

// available reports whether a plan for day may upgrade the deployment (rule 3, Freezes).
func (d *deployment) available(day int) bool {
	return inWindow(d.winMask, day) && !d.frozen(day)
}

// settingAt is the deployment's setting at the end of day.
func (d *deployment) settingAt(day int) setting {
	i := sort.Search(len(d.settings), func(i int) bool { return d.settings[i].day > day })
	if i == 0 {
		return d.settings[0]
	}
	return d.settings[i-1]
}

// scanAt is the latest scan up to the end of day, or nil.
func (d *deployment) scanAt(day int) *scanRec {
	i := sort.Search(len(d.scans), func(i int) bool { return d.scans[i].day > day })
	if i == 0 {
		return nil
	}
	return &d.scans[i-1]
}

type exposure struct {
	adv     *advisory
	version Version // as the latest scan wrote it
	opened  int
	fixBy   int
	closed  int // day it stopped holding, or -1 while open
}

func (e *exposure) openAt(day int) bool {
	return e.opened <= day && (e.closed < 0 || e.closed > day)
}

type advisory struct {
	id        string
	key       pkgKey
	ranges    []Range
	wire      []RangeWire // as published
	sev, lik  int
	pub       int
	exploited *int
}

func (a *advisory) covers(v Version) bool {
	for _, r := range a.ranges {
		if r.Contains(v) {
			return true
		}
	}
	return false
}

func (a *advisory) exploitedBy(day int) bool { return a.exploited != nil && *a.exploited <= day }

// req is one requirement of a release.
type req struct {
	key  pkgKey
	rng  Range
	wire RangeWire // as published
}

type release struct {
	key     pkgKey
	v       Version // as released
	day     int
	reqs    []req
	yanked  bool
	yankDay int
}

type pkgState struct {
	key  pkgKey
	rels []*release // released versions, oldest first
	advs []*advisory
}

// find returns the release that is the same version as v, if any.
func (p *pkgState) find(v Version) *release {
	i := sort.Search(len(p.rels), func(i int) bool { return Compare(p.rels[i].v, v) >= 0 })
	if i < len(p.rels) && Compare(p.rels[i].v, v) == 0 {
		return p.rels[i]
	}
	return nil
}

// newerFrom is the index of the first release newer than v.
func (p *pkgState) newerFrom(v Version) int {
	return sort.Search(len(p.rels), func(i int) bool { return Compare(p.rels[i].v, v) > 0 })
}

// World is the whole domain state. It is not safe for concurrent use; callers serialise.
type World struct {
	deps     map[string]*deployment
	depOrder []string // sorted ids
	pkgs     map[pkgKey]*pkgState
	releases []*release // publication order
	yanks    []*release // yank order
	advs     map[string]*advisory
	advOrder []string // publication order
	freezes  []Freeze // in order given
	plans    map[int]Plan
	planDays []int // order planned
	floor    int   // no history before this day (after importing an older service's state)
}

// New returns an empty world.
func New() *World {
	w := &World{}
	w.clear()
	return w
}

func (w *World) clear() {
	w.deps = map[string]*deployment{}
	w.depOrder = nil
	w.pkgs = map[pkgKey]*pkgState{}
	w.releases, w.yanks = nil, nil
	w.advs = map[string]*advisory{}
	w.advOrder = nil
	w.freezes = nil
	w.plans = map[int]Plan{}
	w.planDays = nil
	w.floor = 0
}

func (w *World) pkg(k pkgKey) *pkgState {
	p := w.pkgs[k]
	if p == nil {
		p = &pkgState{key: k}
		w.pkgs[k] = p
	}
	return p
}

// releaseOf is the release a deployment running v of k runs, or nil.
func (w *World) releaseOf(k pkgKey, v Version) *release {
	if p := w.pkgs[k]; p != nil {
		return p.find(v)
	}
	return nil
}

func validWindows(ws []int) (uint8, bool) {
	if len(ws) == 0 || len(ws) > 7 {
		return 0, false
	}
	var mask uint8
	for _, d := range ws {
		if d < 0 || d > 6 || mask&(1<<d) != 0 {
			return 0, false
		}
		mask |= 1 << d
	}
	return mask, true
}

func inWindow(mask uint8, day int) bool { return mask&(1<<(day%7)) != 0 }

// HistoryFloor is the first day that can be read back with as_of.
func (w *World) HistoryFloor() int { return w.floor }

// SetHistoryFloor raises the first day that can be read back, as after importing the state
// of a service that kept no history.
func (w *World) SetHistoryFloor(day int) {
	if day > w.floor {
		w.floor = day
	}
}

// CheckAsOf refuses an as_of outside the floor and the highest accepted day now.
func (w *World) CheckAsOf(now, asOf int) *Err {
	if asOf < w.floor || asOf > now || asOf < 0 {
		return invalid("as_of must be a day from the first recorded day to the highest accepted day")
	}
	return nil
}

// Reset replaces all state with the given deployments.
func (w *World) Reset(deps []DeploymentInit) *Err {
	built := map[string]*deployment{}
	order := make([]string, 0, len(deps))
	for _, d := range deps {
		if !ValidID(d.DeploymentID) || !ValidID(d.TeamID) {
			return invalid("bad deployment or team id")
		}
		if _, dup := built[d.DeploymentID]; dup {
			return invalid("duplicate deployment_id " + d.DeploymentID)
		}
		if d.Criticality < MinCriticality || d.Criticality > MaxCriticality {
			return invalid("criticality out of range")
		}
		mask, ok := validWindows(d.Windows)
		if !ok {
			return invalid("bad windows")
		}
		windows := append([]int(nil), d.Windows...)
		built[d.DeploymentID] = &deployment{id: d.DeploymentID, team: d.TeamID, crit: d.Criticality,
			windows: windows, winMask: mask, pkgs: map[pkgKey]Version{}, open: map[string]*exposure{},
			settings: []setting{{0, d.Criticality, windows, mask}}}
		order = append(order, d.DeploymentID)
	}
	sort.Strings(order)
	w.clear()
	w.deps, w.depOrder = built, order
	return nil
}

func parsePackage(eco, name, version string) (pkgKey, Version, *Err) {
	if !ValidEcosystem(eco) {
		return pkgKey{}, Version{}, invalid("bad ecosystem")
	}
	if !ValidPackage(name) {
		return pkgKey{}, Version{}, invalid("bad package name")
	}
	v, ok := ParseVersion(eco, version)
	if !ok {
		return pkgKey{}, Version{}, invalid("not a " + eco + " version")
	}
	return pkgKey{eco, name}, v, nil
}

func parseRequires(k pkgKey, requires []Requirement) ([]req, *Err) {
	if len(requires) > MaxRequires {
		return nil, invalid("requires holds at most 10 requirements")
	}
	out := make([]req, 0, len(requires))
	seen := map[string]bool{}
	for _, r := range requires {
		if !ValidPackage(r.Package) {
			return nil, invalid("bad required package name")
		}
		if r.Package == k.name {
			return nil, invalid("a release cannot require its own package")
		}
		if seen[r.Package] {
			return nil, invalid("a package is required twice")
		}
		seen[r.Package] = true
		rng, ok := ParseRange(k.eco, r.Range.Introduced, r.Range.Fixed)
		if !ok {
			return nil, invalid("bad requirement range")
		}
		out = append(out, req{key: pkgKey{k.eco, r.Package}, rng: rng,
			wire: RangeWire{Introduced: copyStr(r.Range.Introduced), Fixed: copyStr(r.Range.Fixed)}})
	}
	return out, nil
}

// AddRelease publishes a release with what it requires. A release of the same version,
// however written, is already_released.
func (w *World) AddRelease(eco, pkg, version string, day int, requires []Requirement) (Release, *Err) {
	k, v, err := parsePackage(eco, pkg, version)
	if err != nil {
		return Release{}, err
	}
	if day < 0 {
		return Release{}, invalid("bad day")
	}
	reqs, err := parseRequires(k, requires)
	if err != nil {
		return Release{}, err
	}
	if p := w.pkgs[k]; p != nil && p.find(v) != nil {
		return Release{}, &Err{CodeAlreadyReleased, eco + " " + pkg + " " + version + " is already released"}
	}
	r := w.addRelease(k, v, day, reqs)
	return r.public(), nil
}

func (r *release) public() Release {
	out := Release{Ecosystem: r.key.eco, Package: r.key.name, Version: r.v.text, Day: r.day,
		Requires: make([]Requirement, 0, len(r.reqs))}
	for _, q := range r.reqs {
		out.Requires = append(out.Requires, Requirement{Package: q.key.name,
			Range: RangeWire{Introduced: copyStr(q.wire.Introduced), Fixed: copyStr(q.wire.Fixed)}})
	}
	return out
}

func (w *World) addRelease(k pkgKey, v Version, day int, reqs []req) *release {
	p := w.pkg(k)
	r := &release{key: k, v: v, day: day, reqs: reqs}
	i := p.newerFrom(v)
	p.rels = append(p.rels, nil)
	copy(p.rels[i+1:], p.rels[i:])
	p.rels[i] = r
	w.releases = append(w.releases, r)
	return r
}

// AddYank yanks the release that is the same version as version. The answer names the
// release as it was released.
func (w *World) AddYank(eco, pkg, version string, day int) (Yank, *Err) {
	k, v, err := parsePackage(eco, pkg, version)
	if err != nil {
		return Yank{}, err
	}
	if day < 0 {
		return Yank{}, invalid("bad day")
	}
	r := w.releaseOf(k, v)
	if r == nil {
		return Yank{}, &Err{CodeUnknownRelease, eco + " " + pkg + " " + version + " is not released"}
	}
	if r.yanked {
		return Yank{}, &Err{CodeAlreadyYanked, eco + " " + pkg + " " + r.v.text + " is already yanked"}
	}
	r.yanked, r.yankDay = true, day
	w.yanks = append(w.yanks, r)
	return r.yank(), nil
}

func (r *release) yank() Yank {
	return Yank{Ecosystem: r.key.eco, Package: r.key.name, Version: r.v.text, Day: r.yankDay}
}

// AddFreeze freezes a deployment on days from to until.
func (w *World) AddFreeze(depID string, from, until, day int) (Freeze, *Err) {
	if day < 0 || from < day || until < from {
		return Freeze{}, invalid("a freeze needs day <= from <= until")
	}
	d := w.deps[depID]
	if d == nil {
		return Freeze{}, notFound("no deployment " + depID)
	}
	f := Freeze{DeploymentID: depID, From: from, Until: until, Day: day}
	d.freezes = append(d.freezes, [2]int{from, until})
	w.freezes = append(w.freezes, f)
	return f, nil
}

func parseAdvisory(a Advisory) (*advisory, *Err) {
	if !ValidID(a.AdvisoryID) {
		return nil, invalid("bad advisory_id")
	}
	if !ValidEcosystem(a.Ecosystem) {
		return nil, invalid("bad ecosystem")
	}
	if !ValidPackage(a.Package) {
		return nil, invalid("bad package name")
	}
	if len(a.Ranges) < 1 || len(a.Ranges) > MaxRanges {
		return nil, invalid("ranges must hold 1 to 10 ranges")
	}
	if a.Severity < 0 || a.Severity > MaxSeverity {
		return nil, invalid("severity out of range")
	}
	if a.Likelihood < 0 || a.Likelihood > MaxLikelihood {
		return nil, invalid("likelihood out of range")
	}
	if a.PublishedDay < 0 {
		return nil, invalid("bad day")
	}
	out := &advisory{id: a.AdvisoryID, key: pkgKey{a.Ecosystem, a.Package}, sev: a.Severity,
		lik: a.Likelihood, pub: a.PublishedDay}
	for _, rw := range a.Ranges {
		r, ok := ParseRange(a.Ecosystem, rw.Introduced, rw.Fixed)
		if !ok {
			return nil, invalid("bad range")
		}
		out.ranges = append(out.ranges, r)
		out.wire = append(out.wire, RangeWire{Introduced: copyStr(rw.Introduced), Fixed: copyStr(rw.Fixed)})
	}
	return out, nil
}

// AddAdvisory publishes an advisory and opens the exposures it causes on its published day.
func (w *World) AddAdvisory(a Advisory) (Advisory, *Err) {
	adv, err := parseAdvisory(a)
	if err != nil {
		return Advisory{}, err
	}
	if a.ExploitedDay != nil {
		return Advisory{}, invalid("exploited_day is not accepted on publication")
	}
	if _, dup := w.advs[adv.id]; dup {
		return Advisory{}, &Err{CodeAlreadyExists, "advisory " + adv.id + " already exists"}
	}
	w.insertAdvisory(adv)
	for _, id := range w.depOrder {
		d := w.deps[id]
		if v, runs := d.pkgs[adv.key]; runs && adv.covers(v) {
			d.openExposure(adv, v, adv.pub)
		}
	}
	return adv.public(), nil
}

func (d *deployment) openExposure(adv *advisory, v Version, day int) {
	e := &exposure{adv: adv, version: v, opened: day, fixBy: FixBy(day, adv.sev), closed: -1}
	d.open[adv.id] = e
	d.hist = append(d.hist, e)
}

func (w *World) insertAdvisory(adv *advisory) {
	w.advs[adv.id] = adv
	w.advOrder = append(w.advOrder, adv.id)
	p := w.pkg(adv.key)
	p.advs = append(p.advs, adv)
}

func (a *advisory) public() Advisory {
	out := Advisory{AdvisoryID: a.id, Ecosystem: a.key.eco, Package: a.key.name, Severity: a.sev,
		Likelihood: a.lik, PublishedDay: a.pub, Ranges: make([]RangeWire, len(a.wire))}
	for i, r := range a.wire {
		out.Ranges[i] = RangeWire{Introduced: copyStr(r.Introduced), Fixed: copyStr(r.Fixed)}
	}
	if a.exploited != nil {
		d := *a.exploited
		out.ExploitedDay = &d
	}
	return out
}

func copyStr(s *string) *string {
	if s == nil {
		return nil
	}
	c := *s
	return &c
}

// MarkExploited flags an advisory exploited on day.
func (w *World) MarkExploited(id string, day int) (Advisory, *Err) {
	adv := w.advs[id]
	if adv == nil {
		return Advisory{}, notFound("no advisory " + id)
	}
	if day < 0 {
		return Advisory{}, invalid("bad day")
	}
	if adv.exploited != nil {
		return Advisory{}, &Err{CodeAlreadyExploited, "advisory " + id + " is already flagged"}
	}
	d := day
	adv.exploited = &d
	return adv.public(), nil
}

// GetAdvisory returns an advisory.
func (w *World) GetAdvisory(id string) (Advisory, *Err) {
	adv := w.advs[id]
	if adv == nil {
		return Advisory{}, notFound("no advisory " + id)
	}
	return adv.public(), nil
}

// HasAdvisory reports whether the advisory exists.
func (w *World) HasAdvisory(id string) bool { return w.advs[id] != nil }

// HasDeployment reports whether the deployment exists.
func (w *World) HasDeployment(id string) bool { return w.deps[id] != nil }

// TeamOf returns a deployment's team.
func (w *World) TeamOf(depID string) (string, bool) {
	d := w.deps[depID]
	if d == nil {
		return "", false
	}
	return d.team, true
}

// ApplyScan replaces what a deployment runs as of day and opens and closes its exposures.
func (w *World) ApplyScan(depID string, day int, pkgs []PkgVer) (Deployment, *Err) {
	d := w.deps[depID]
	if d == nil {
		return Deployment{}, notFound("no deployment " + depID)
	}
	if day < 0 {
		return Deployment{}, invalid("bad day")
	}
	running := make(map[pkgKey]Version, len(pkgs))
	for _, pv := range pkgs {
		k, v, err := parsePackage(pv.Ecosystem, pv.Package, pv.Version)
		if err != nil {
			return Deployment{}, err
		}
		if _, dup := running[k]; dup {
			return Deployment{}, invalid(pv.Ecosystem + " " + pv.Package + " listed twice")
		}
		running[k] = v
	}
	for _, pv := range pkgs {
		k := pkgKey{pv.Ecosystem, pv.Package}
		if w.releaseOf(k, running[k]) == nil {
			return Deployment{}, &Err{CodeUnknownRelease, pv.Ecosystem + " " + pv.Package + " " + pv.Version + " is not released"}
		}
	}
	w.scan(d, day, running)
	return w.deploymentOut(d, d.settingAt(day), d.scanAt(day)), nil
}

func (w *World) scan(d *deployment, day int, running map[pkgKey]Version) {
	d.pkgs = running
	sd := day
	d.lastScan = &sd
	d.scans = append(d.scans, scanRec{day, running})
	holding := map[string]*advisory{}
	for k, v := range running {
		if p := w.pkgs[k]; p != nil {
			for _, adv := range p.advs {
				if adv.covers(v) {
					holding[adv.id] = adv
				}
			}
		}
	}
	for _, id := range sortedKeys(d.open) {
		if holding[id] == nil {
			d.open[id].closed = day
			delete(d.open, id)
		}
	}
	for _, id := range sortedKeys(holding) {
		adv := holding[id]
		v := running[adv.key]
		if e := d.open[id]; e != nil {
			e.version = v
		} else {
			d.openExposure(adv, v, day)
		}
	}
}

// ApplyChange changes a deployment's criticality and/or windows from day on. A nil crit or
// nil windows leaves that value unchanged.
func (w *World) ApplyChange(depID string, day int, crit *int, windows []int) (Deployment, *Err) {
	d := w.deps[depID]
	if d == nil {
		return Deployment{}, notFound("no deployment " + depID)
	}
	if day < 0 {
		return Deployment{}, invalid("bad day")
	}
	if crit == nil && windows == nil {
		return Deployment{}, invalid("a change needs criticality or windows")
	}
	if crit != nil && (*crit < MinCriticality || *crit > MaxCriticality) {
		return Deployment{}, invalid("criticality out of range")
	}
	var mask uint8
	if windows != nil {
		var ok bool
		if mask, ok = validWindows(windows); !ok {
			return Deployment{}, invalid("bad windows")
		}
	}
	if crit != nil {
		d.crit = *crit
	}
	if windows != nil {
		d.windows, d.winMask = append([]int(nil), windows...), mask
	}
	d.settings = append(d.settings, setting{day, d.crit, d.windows, d.winMask})
	return w.deploymentOut(d, d.settingAt(day), d.scanAt(day)), nil
}

// GetDeployment returns a deployment's record now, or as it stood at the end of day *asOf.
func (w *World) GetDeployment(id string, now int, asOf *int) (Deployment, *Err) {
	d := w.deps[id]
	if d == nil {
		return Deployment{}, notFound("no deployment " + id)
	}
	if asOf == nil {
		var last *scanRec
		if len(d.scans) > 0 {
			last = &d.scans[len(d.scans)-1]
		}
		return w.deploymentOut(d, setting{crit: d.crit, windows: d.windows}, last), nil
	}
	if err := w.CheckAsOf(now, *asOf); err != nil {
		return Deployment{}, err
	}
	return w.deploymentOut(d, d.settingAt(*asOf), d.scanAt(*asOf)), nil
}

func sortedPkgKeys(m map[pkgKey]Version) []pkgKey {
	keys := make([]pkgKey, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].less(keys[j]) })
	return keys
}

func (w *World) deploymentOut(d *deployment, s setting, sc *scanRec) Deployment {
	out := Deployment{DeploymentID: d.id, TeamID: d.team, Criticality: s.crit,
		Windows: append([]int{}, s.windows...), Packages: []PkgVer{}}
	if sc != nil {
		for _, k := range sortedPkgKeys(sc.pkgs) {
			out.Packages = append(out.Packages, PkgVer{Ecosystem: k.eco, Package: k.name, Version: sc.pkgs[k].text})
		}
		day := sc.day
		out.LastScanDay = &day
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// tops returns, for each package of running, the names of the top-level packages that reach
// it by requirements between running packages (stage 3, Top-level packages).
func (w *World) tops(running map[pkgKey]Version) map[pkgKey][]string {
	edges := make(map[pkgKey][]pkgKey, len(running))
	required := map[pkgKey]bool{}
	for k, v := range running {
		if r := w.releaseOf(k, v); r != nil {
			for _, q := range r.reqs {
				if _, runs := running[q.key]; runs {
					edges[k] = append(edges[k], q.key)
					required[q.key] = true
				}
			}
		}
	}
	via := make(map[pkgKey]map[string]bool, len(running))
	for _, top := range sortedPkgKeys(running) {
		if required[top] {
			continue
		}
		seen := map[pkgKey]bool{}
		stack := []pkgKey{top}
		for len(stack) > 0 {
			k := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[k] {
				continue
			}
			seen[k] = true
			if via[k] == nil {
				via[k] = map[string]bool{}
			}
			via[k][top.name] = true
			stack = append(stack, edges[k]...)
		}
	}
	out := make(map[pkgKey][]string, len(running))
	for k := range running {
		names := make([]string, 0, len(via[k]))
		for n := range via[k] {
			names = append(names, n)
		}
		sort.Strings(names)
		out[k] = names
	}
	return out
}

func exposureOut(d *deployment, e *exposure, pkgs map[pkgKey]Version, via map[pkgKey][]string, day int) Exposure {
	k := e.adv.key
	return Exposure{DeploymentID: d.id, AdvisoryID: e.adv.id, Ecosystem: k.eco, Package: k.name,
		Version: pkgs[k].text, Via: append([]string{}, via[k]...), OpenedDay: e.opened, FixBy: e.fixBy,
		Exploited: e.adv.exploitedBy(day), Overdue: day > e.fixBy}
}

// openAt lists a deployment's exposures open at the end of day (all open ones when day is
// now), sorted by advisory id, with what it ran then.
func (d *deployment) openAt(day int, now bool) ([]*exposure, map[pkgKey]Version) {
	var out []*exposure
	if now {
		for _, e := range d.open {
			out = append(out, e)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].adv.id < out[j].adv.id })
		return out, d.pkgs
	}
	for _, e := range d.hist {
		if e.openAt(day) {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].adv.id < out[j].adv.id })
	pkgs := map[pkgKey]Version{}
	if sc := d.scanAt(day); sc != nil {
		pkgs = sc.pkgs
	}
	return out, pkgs
}

// Exposures lists open exposures for ops: see ExposuresFor.
func (w *World) Exposures(now int, asOf *int, depFilter, eco string, after *[2]string, limit int) ([]Exposure, bool, *Err) {
	return w.ExposuresFor(now, asOf, "", depFilter, eco, after, limit)
}

// ExposuresFor lists the exposures open now, or at the end of day *asOf, in deployment_id
// then advisory_id order: only of team's deployments unless team is "", only of depFilter
// unless it is "", only of packages in eco unless it is "", strictly after `after` when set,
// at most limit rows; hasMore tells whether rows remain. Existence and visibility of
// depFilter are the caller's to check.
func (w *World) ExposuresFor(now int, asOf *int, team, depFilter, eco string, after *[2]string, limit int) ([]Exposure, bool, *Err) {
	day := now
	if asOf != nil {
		if err := w.CheckAsOf(now, *asOf); err != nil {
			return nil, false, err
		}
		day = *asOf
	}
	out := []Exposure{}
	for _, depID := range w.depOrder {
		if depFilter != "" && depID != depFilter {
			continue
		}
		if after != nil && depID < after[0] {
			continue
		}
		d := w.deps[depID]
		if team != "" && d.team != team {
			continue
		}
		list, pkgs := d.openAt(day, asOf == nil)
		var via map[pkgKey][]string
		for _, e := range list {
			if after != nil && depID == after[0] && e.adv.id <= after[1] {
				continue
			}
			if eco != "" && e.adv.key.eco != eco {
				continue
			}
			if len(out) == limit {
				return out, true, nil
			}
			if via == nil {
				via = w.tops(pkgs)
			}
			out = append(out, exposureOut(d, e, pkgs, via, day))
		}
	}
	return out, false, nil
}

// Summary returns the fleet now, or as it stood at the end of day *asOf (spec §11).
func (w *World) Summary(now int, asOf *int) (Summary, *Err) {
	day := now
	if asOf != nil {
		if err := w.CheckAsOf(now, *asOf); err != nil {
			return Summary{}, err
		}
		day = *asOf
	}
	s := Summary{Day: day}
	for _, id := range w.depOrder {
		d := w.deps[id]
		crit := d.crit
		if asOf != nil {
			crit = d.settingAt(day).crit
		}
		list, _ := d.openAt(day, asOf == nil)
		for _, e := range list {
			s.OpenExposures++
			if day > e.fixBy {
				s.Overdue++
			}
			if e.adv.exploitedBy(day) {
				s.ExploitedOpen++
			}
			s.Risk += Weight(crit, e.adv.sev, e.adv.exploited, day, e.fixBy)
		}
	}
	return s, nil
}

// GetPlan returns the plan recorded for day, if any.
func (w *World) GetPlan(day int) (Plan, bool) {
	p, ok := w.plans[day]
	if !ok {
		return Plan{}, false
	}
	return copyPlan(p), true
}

func copyPlan(p Plan) Plan {
	p.Upgrades = append([]Upgrade{}, p.Upgrades...)
	return p
}
