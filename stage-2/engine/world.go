package engine

import (
	"sort"
)

type deployment struct {
	id, team string
	crit     int
	windows  []int // as given
	winMask  uint8
	pkgs     map[string]Version // what the latest scan reported
	lastScan *int
	open     map[string]*exposure // advisory id -> open exposure
}

type exposure struct {
	adv     *advisory
	pkg     string
	version Version
	opened  int
	fixBy   int
}

type advisory struct {
	id, pkg   string
	ranges    []Range
	wire      []RangeWire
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

type pkgState struct {
	versions []Version // released, oldest first
	advs     []*advisory
}

// World is the whole domain state. It is not safe for concurrent use; callers serialise.
type World struct {
	deps     map[string]*deployment
	depOrder []string // sorted ids
	pkgs     map[string]*pkgState
	releases []Release // publication order
	advs     map[string]*advisory
	advOrder []string // publication order
	plans    map[int]Plan
	planDays []int // order planned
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
	w.pkgs = map[string]*pkgState{}
	w.releases = nil
	w.advs = map[string]*advisory{}
	w.advOrder = nil
	w.plans = map[int]Plan{}
	w.planDays = nil
}

func (w *World) pkg(name string) *pkgState {
	p := w.pkgs[name]
	if p == nil {
		p = &pkgState{}
		w.pkgs[name] = p
	}
	return p
}

func (p *pkgState) released(v Version) bool {
	i := sort.Search(len(p.versions), func(i int) bool { return Compare(p.versions[i], v) >= 0 })
	return i < len(p.versions) && p.versions[i] == v
}

// newerFrom is the index of the first released version newer than v.
func (p *pkgState) newerFrom(v Version) int {
	return sort.Search(len(p.versions), func(i int) bool { return Compare(p.versions[i], v) > 0 })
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
		built[d.DeploymentID] = &deployment{id: d.DeploymentID, team: d.TeamID, crit: d.Criticality,
			windows: append([]int(nil), d.Windows...), winMask: mask,
			pkgs: map[string]Version{}, open: map[string]*exposure{}}
		order = append(order, d.DeploymentID)
	}
	sort.Strings(order)
	w.clear()
	w.deps, w.depOrder = built, order
	return nil
}

// AddRelease publishes a release.
func (w *World) AddRelease(pkg, version string, day int) (Release, *Err) {
	if !ValidPackage(pkg) {
		return Release{}, invalid("bad package name")
	}
	v, ok := ParseVersion(version)
	if !ok {
		return Release{}, invalid("bad version")
	}
	if day < 0 {
		return Release{}, invalid("bad day")
	}
	if p := w.pkgs[pkg]; p != nil && p.released(v) {
		return Release{}, &Err{CodeAlreadyReleased, pkg + " " + version + " is already released"}
	}
	w.addRelease(pkg, v, day)
	return w.releases[len(w.releases)-1], nil
}

func (w *World) addRelease(pkg string, v Version, day int) {
	p := w.pkg(pkg)
	i := p.newerFrom(v)
	p.versions = append(p.versions, Version{})
	copy(p.versions[i+1:], p.versions[i:])
	p.versions[i] = v
	w.releases = append(w.releases, Release{Package: pkg, Version: v.String(), Day: day})
}

func parseAdvisory(a Advisory) (*advisory, *Err) {
	if !ValidID(a.AdvisoryID) {
		return nil, invalid("bad advisory_id")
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
	out := &advisory{id: a.AdvisoryID, pkg: a.Package, sev: a.Severity, lik: a.Likelihood,
		pub: a.PublishedDay}
	for _, rw := range a.Ranges {
		r, ok := ParseRange(rw.Introduced, rw.Fixed)
		if !ok {
			return nil, invalid("bad range")
		}
		out.ranges = append(out.ranges, r)
		out.wire = append(out.wire, RangeWire{Introduced: strPtr(r.Introduced), Fixed: strPtr(r.Fixed)})
	}
	return out, nil
}

func strPtr(v *Version) *string {
	if v == nil {
		return nil
	}
	s := v.String()
	return &s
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
		if v, runs := d.pkgs[adv.pkg]; runs && adv.covers(v) {
			d.open[adv.id] = &exposure{adv: adv, pkg: adv.pkg, version: v, opened: adv.pub,
				fixBy: FixBy(adv.pub, adv.sev)}
		}
	}
	return adv.public(), nil
}

func (w *World) insertAdvisory(adv *advisory) {
	w.advs[adv.id] = adv
	w.advOrder = append(w.advOrder, adv.id)
	p := w.pkg(adv.pkg)
	p.advs = append(p.advs, adv)
}

func (a *advisory) public() Advisory {
	out := Advisory{AdvisoryID: a.id, Package: a.pkg, Severity: a.sev, Likelihood: a.lik,
		PublishedDay: a.pub, Ranges: make([]RangeWire, len(a.wire))}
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
	running := make(map[string]Version, len(pkgs))
	for _, pv := range pkgs {
		if !ValidPackage(pv.Package) {
			return Deployment{}, invalid("bad package name")
		}
		v, ok := ParseVersion(pv.Version)
		if !ok {
			return Deployment{}, invalid("bad version")
		}
		if _, dup := running[pv.Package]; dup {
			return Deployment{}, invalid("package " + pv.Package + " listed twice")
		}
		running[pv.Package] = v
	}
	for _, pv := range pkgs {
		p := w.pkgs[pv.Package]
		if p == nil || !p.released(running[pv.Package]) {
			return Deployment{}, &Err{CodeUnknownRelease, pv.Package + " " + pv.Version + " is not released"}
		}
	}
	w.scan(d, day, running)
	return d.public(), nil
}

func (w *World) scan(d *deployment, day int, running map[string]Version) {
	d.pkgs = running
	sd := day
	d.lastScan = &sd
	holding := map[string]*advisory{}
	for name, v := range running {
		if p := w.pkgs[name]; p != nil {
			for _, adv := range p.advs {
				if adv.covers(v) {
					holding[adv.id] = adv
				}
			}
		}
	}
	for id := range d.open {
		if holding[id] == nil {
			delete(d.open, id)
		}
	}
	for id, adv := range holding {
		v := running[adv.pkg]
		if e := d.open[id]; e != nil {
			e.version = v
		} else {
			d.open[id] = &exposure{adv: adv, pkg: adv.pkg, version: v, opened: day,
				fixBy: FixBy(day, adv.sev)}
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
	return d.public(), nil
}

// GetDeployment returns a deployment's record.
func (w *World) GetDeployment(id string) (Deployment, *Err) {
	d := w.deps[id]
	if d == nil {
		return Deployment{}, notFound("no deployment " + id)
	}
	return d.public(), nil
}

func (d *deployment) public() Deployment {
	out := Deployment{DeploymentID: d.id, TeamID: d.team, Criticality: d.crit,
		Windows: append([]int{}, d.windows...), Packages: make([]PkgVer, 0, len(d.pkgs))}
	for _, name := range sortedKeys(d.pkgs) {
		out.Packages = append(out.Packages, PkgVer{Package: name, Version: d.pkgs[name].String()})
	}
	if d.lastScan != nil {
		s := *d.lastScan
		out.LastScanDay = &s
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

func (d *deployment) exposureOut(id string, now int) Exposure {
	e := d.open[id]
	return Exposure{DeploymentID: d.id, AdvisoryID: id, Package: e.pkg, Version: e.version.String(),
		OpenedDay: e.opened, FixBy: e.fixBy, Exploited: e.adv.exploited != nil, Overdue: now > e.fixBy}
}

// Exposures lists open exposures for ops: see ExposuresFor.
func (w *World) Exposures(now int, depFilter string, after *[2]string, limit int) ([]Exposure, bool) {
	return w.ExposuresFor(now, "", depFilter, after, limit)
}

// ExposuresFor lists open exposures in deployment_id then advisory_id order, only of team's
// deployments unless team is "", only of depFilter unless it is "", strictly after `after`
// when set, at most limit rows; hasMore tells whether rows remain. Existence and visibility
// of depFilter are the caller's to check (404).
func (w *World) ExposuresFor(now int, team, depFilter string, after *[2]string, limit int) ([]Exposure, bool) {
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
		for _, advID := range sortedKeys(d.open) {
			if after != nil && depID == after[0] && advID <= after[1] {
				continue
			}
			if len(out) == limit {
				return out, true
			}
			out = append(out, d.exposureOut(advID, now))
		}
	}
	return out, false
}

// Summary returns the fleet as of day now (spec §11).
func (w *World) Summary(now int) Summary {
	s := Summary{Day: now}
	for _, d := range w.deps {
		for _, e := range d.open {
			s.OpenExposures++
			if now > e.fixBy {
				s.Overdue++
			}
			if e.adv.exploited != nil {
				s.ExploitedOpen++
			}
			s.Risk += Weight(d.crit, e.adv.sev, e.adv.exploited, now, e.fixBy)
		}
	}
	return s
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
