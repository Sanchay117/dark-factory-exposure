package engine

import (
	"bytes"
	"encoding/json"
	"io"
)

const (
	snapshotFormat = "exposure-engine/3"
	format2        = "exposure-engine/2" // what the stage-2 engine exported
	format1        = "exposure-engine/1" // what the stage-1 engine exported
)

type snapDoc struct {
	Format      string        `json:"format"`
	Floor       int           `json:"floor"`
	Deployments []snapDep     `json:"deployments"`
	Releases    []snapRelease `json:"releases"`
	Yanks       []snapYank    `json:"yanks"`
	Freezes     []snapFreeze  `json:"freezes"`
	Advisories  []snapAdv     `json:"advisories"`
	Exposures   []snapExp     `json:"exposures"`
	Plans       []snapPlan    `json:"plans"`
}

type snapDep struct {
	ID       string        `json:"deployment_id"`
	Team     string        `json:"team_id"`
	Settings []snapSetting `json:"settings"`
	Scans    []snapScan    `json:"scans"`
}

type snapSetting struct {
	Day         int   `json:"day"`
	Criticality int   `json:"criticality"`
	Windows     []int `json:"windows"`
}

type snapScan struct {
	Day      int          `json:"day"`
	Packages []snapPkgVer `json:"packages"`
}

type snapPkgVer struct {
	Ecosystem string `json:"ecosystem"`
	Package   string `json:"package"`
	Version   string `json:"version"`
}

type snapReq struct {
	Package string    `json:"package"`
	Range   snapRange `json:"range"`
}

type snapRelease struct {
	Ecosystem string    `json:"ecosystem"`
	Package   string    `json:"package"`
	Version   string    `json:"version"`
	Day       int       `json:"day"`
	Requires  []snapReq `json:"requires"`
}

type snapYank struct {
	Ecosystem string `json:"ecosystem"`
	Package   string `json:"package"`
	Version   string `json:"version"`
	Day       int    `json:"day"`
}

type snapFreeze struct {
	Deployment string `json:"deployment_id"`
	From       int    `json:"from"`
	Until      int    `json:"until"`
	Day        int    `json:"day"`
}

type snapRange struct {
	Introduced *string `json:"introduced"`
	Fixed      *string `json:"fixed"`
}

type snapAdv struct {
	ID           string      `json:"advisory_id"`
	Ecosystem    string      `json:"ecosystem"`
	Package      string      `json:"package"`
	Ranges       []snapRange `json:"ranges"`
	Severity     int         `json:"severity"`
	Likelihood   int         `json:"likelihood"`
	PublishedDay int         `json:"published_day"`
	ExploitedDay *int        `json:"exploited_day"`
}

// snapExp is one exposure ever opened, in the order opened per deployment.
type snapExp struct {
	Deployment string `json:"deployment_id"`
	Advisory   string `json:"advisory_id"`
	Version    string `json:"version"`
	OpenedDay  int    `json:"opened_day"`
	FixBy      int    `json:"fix_by"`
	ClosedDay  *int   `json:"closed_day"`
}

type snapPlan struct {
	Day      int           `json:"day"`
	Slots    int           `json:"slots"`
	Upgrades []snapUpgrade `json:"upgrades"`
}

type snapUpgrade struct {
	Deployment string `json:"deployment_id"`
	Ecosystem  string `json:"ecosystem"`
	Package    string `json:"package"`
	Version    string `json:"version"`
}

func pkgList(m map[pkgKey]Version) []snapPkgVer {
	out := []snapPkgVer{}
	for _, k := range sortedPkgKeys(m) {
		out = append(out, snapPkgVer{k.eco, k.name, m[k].text})
	}
	return out
}

// Export returns the whole domain state, with its history, as a JSON document that Import
// restores exactly.
func (w *World) Export() ([]byte, error) {
	doc := snapDoc{Format: snapshotFormat, Floor: w.floor, Deployments: []snapDep{},
		Releases: []snapRelease{}, Yanks: []snapYank{}, Freezes: []snapFreeze{},
		Advisories: []snapAdv{}, Exposures: []snapExp{}, Plans: []snapPlan{}}
	for _, id := range w.depOrder {
		d := w.deps[id]
		sd := snapDep{ID: d.id, Team: d.team, Settings: []snapSetting{}, Scans: []snapScan{}}
		for _, s := range d.settings {
			sd.Settings = append(sd.Settings, snapSetting{s.day, s.crit, append([]int{}, s.windows...)})
		}
		for _, sc := range d.scans {
			sd.Scans = append(sd.Scans, snapScan{sc.day, pkgList(sc.pkgs)})
		}
		doc.Deployments = append(doc.Deployments, sd)
		for _, e := range d.hist {
			se := snapExp{d.id, e.adv.id, e.version.text, e.opened, e.fixBy, nil}
			if e.closed >= 0 {
				c := e.closed
				se.ClosedDay = &c
			}
			doc.Exposures = append(doc.Exposures, se)
		}
	}
	for _, r := range w.releases {
		sr := snapRelease{r.key.eco, r.key.name, r.v.text, r.day, []snapReq{}}
		for _, q := range r.reqs {
			sr.Requires = append(sr.Requires, snapReq{q.key.name, snapRange{q.wire.Introduced, q.wire.Fixed}})
		}
		doc.Releases = append(doc.Releases, sr)
	}
	for _, r := range w.yanks {
		doc.Yanks = append(doc.Yanks, snapYank{r.key.eco, r.key.name, r.v.text, r.yankDay})
	}
	for _, f := range w.freezes {
		doc.Freezes = append(doc.Freezes, snapFreeze{f.DeploymentID, f.From, f.Until, f.Day})
	}
	for _, id := range w.advOrder {
		a := w.advs[id].public()
		sa := snapAdv{ID: a.AdvisoryID, Ecosystem: a.Ecosystem, Package: a.Package, Severity: a.Severity,
			Likelihood: a.Likelihood, PublishedDay: a.PublishedDay, ExploitedDay: a.ExploitedDay}
		for _, r := range a.Ranges {
			sa.Ranges = append(sa.Ranges, snapRange{r.Introduced, r.Fixed})
		}
		doc.Advisories = append(doc.Advisories, sa)
	}
	for _, day := range w.planDays {
		p := w.plans[day]
		sp := snapPlan{Day: p.Day, Slots: p.Slots, Upgrades: []snapUpgrade{}}
		for _, u := range p.Upgrades {
			sp.Upgrades = append(sp.Upgrades, snapUpgrade{u.DeploymentID, u.Ecosystem, u.Package, u.Version})
		}
		doc.Plans = append(doc.Plans, sp)
	}
	return json.Marshal(doc)
}

func strictDecode(b []byte, into any) bool {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
}

// Import replaces the state with a document Export wrote, or one the stage-2 or stage-1
// engine wrote (no requirements; stage 1: every package plain; no history before it),
// after checking it strictly; on any error the state is unchanged. After an older
// document, the caller sets the history floor to the highest day it records.
func (w *World) Import(b []byte) *Err {
	var head struct {
		Format string `json:"format"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return invalid("not an engine snapshot")
	}
	var doc snapDoc
	switch head.Format {
	case snapshotFormat:
		if !strictDecode(b, &doc) {
			return invalid("not an engine snapshot")
		}
	case format2:
		var old doc2
		if !strictDecode(b, &old) || old.Yanks == nil || old.Freezes == nil {
			return invalid("not a stage-2 engine snapshot")
		}
		doc = old.upgrade()
	case format1:
		var old doc1
		if !strictDecode(b, &old) {
			return invalid("not a stage-1 engine snapshot")
		}
		doc = old.upgrade().upgrade()
	default:
		return invalid("not an engine snapshot")
	}
	if doc.Deployments == nil || doc.Releases == nil || doc.Yanks == nil || doc.Freezes == nil ||
		doc.Advisories == nil || doc.Exposures == nil || doc.Plans == nil {
		return invalid("not an engine snapshot")
	}
	nw, err := build(doc)
	if err != nil {
		return err
	}
	*w = *nw
	return nil
}

func build(doc snapDoc) (*World, *Err) {
	if doc.Floor < 0 {
		return nil, invalid("snapshot floor")
	}
	nw := New()
	inits := make([]DeploymentInit, 0, len(doc.Deployments))
	for _, d := range doc.Deployments {
		if len(d.Settings) == 0 || d.Settings[0].Day != 0 || d.Scans == nil {
			return nil, invalid("snapshot deployment history")
		}
		inits = append(inits, DeploymentInit{d.ID, d.Team, d.Settings[0].Criticality, d.Settings[0].Windows})
	}
	if err := nw.Reset(inits); err != nil {
		return nil, err
	}
	nw.floor = doc.Floor
	for _, r := range doc.Releases {
		if r.Requires == nil {
			return nil, invalid("snapshot release requires")
		}
		reqs := make([]Requirement, 0, len(r.Requires))
		for _, q := range r.Requires {
			reqs = append(reqs, Requirement{q.Package, RangeWire{q.Range.Introduced, q.Range.Fixed}})
		}
		if _, err := nw.AddRelease(r.Ecosystem, r.Package, r.Version, r.Day, reqs); err != nil {
			return nil, invalid("snapshot release: " + err.Msg)
		}
	}
	for _, y := range doc.Yanks {
		got, err := nw.AddYank(y.Ecosystem, y.Package, y.Version, y.Day)
		if err != nil || got.Version != y.Version {
			return nil, invalid("snapshot yank")
		}
	}
	for _, f := range doc.Freezes {
		if _, err := nw.AddFreeze(f.Deployment, f.From, f.Until, f.Day); err != nil {
			return nil, invalid("snapshot freeze")
		}
	}
	for _, sa := range doc.Advisories {
		a := Advisory{AdvisoryID: sa.ID, Ecosystem: sa.Ecosystem, Package: sa.Package, Severity: sa.Severity,
			Likelihood: sa.Likelihood, PublishedDay: sa.PublishedDay}
		for _, r := range sa.Ranges {
			a.Ranges = append(a.Ranges, RangeWire{r.Introduced, r.Fixed})
		}
		adv, err := parseAdvisory(a)
		if err != nil {
			return nil, err
		}
		if nw.advs[adv.id] != nil {
			return nil, invalid("snapshot advisory twice")
		}
		if sa.ExploitedDay != nil {
			if *sa.ExploitedDay < 0 {
				return nil, invalid("snapshot exploited_day")
			}
			d := *sa.ExploitedDay
			adv.exploited = &d
		}
		nw.insertAdvisory(adv)
	}
	for _, sd := range doc.Deployments {
		d := nw.deps[sd.ID]
		for _, s := range sd.Settings[1:] {
			mask, ok := validWindows(s.Windows)
			last := d.settings[len(d.settings)-1]
			if !ok || s.Day < last.day || s.Criticality < MinCriticality || s.Criticality > MaxCriticality {
				return nil, invalid("snapshot settings")
			}
			d.settings = append(d.settings, setting{s.Day, s.Criticality, append([]int(nil), s.Windows...), mask})
		}
		last := d.settings[len(d.settings)-1]
		d.crit, d.windows, d.winMask = last.crit, last.windows, last.mask
		for i, sc := range sd.Scans {
			if sc.Packages == nil || sc.Day < 0 || (i > 0 && sc.Day < sd.Scans[i-1].Day) {
				return nil, invalid("snapshot scans")
			}
			running := map[pkgKey]Version{}
			var prev pkgKey
			for j, pv := range sc.Packages {
				k, v, err := parsePackage(pv.Ecosystem, pv.Package, pv.Version)
				if err != nil || nw.releaseOf(k, v) == nil || (j > 0 && !prev.less(k)) {
					return nil, invalid("snapshot packages")
				}
				prev = k
				running[k] = v
			}
			d.scans = append(d.scans, scanRec{sc.Day, running})
			d.pkgs = running
			day := sc.Day
			d.lastScan = &day
		}
	}
	for _, se := range doc.Exposures {
		d := nw.deps[se.Deployment]
		adv := nw.advs[se.Advisory]
		if d == nil || adv == nil || se.OpenedDay < 0 || se.FixBy != FixBy(se.OpenedDay, adv.sev) {
			return nil, invalid("snapshot exposure")
		}
		v, ok := ParseVersion(adv.key.eco, se.Version)
		if !ok {
			return nil, invalid("snapshot exposure version")
		}
		e := &exposure{adv: adv, version: v, opened: se.OpenedDay, fixBy: se.FixBy, closed: -1}
		if se.ClosedDay != nil {
			if *se.ClosedDay < se.OpenedDay {
				return nil, invalid("snapshot exposure closed before it opened")
			}
			e.closed = *se.ClosedDay
		} else {
			cur, runs := d.pkgs[adv.key]
			if d.open[adv.id] != nil || !runs || cur.text != se.Version || !adv.covers(cur) {
				return nil, invalid("snapshot exposure")
			}
			e.version = cur
			d.open[adv.id] = e
		}
		d.hist = append(d.hist, e)
	}
	for _, d := range nw.deps { // every exposure that holds must be open
		for k, v := range d.pkgs {
			for _, adv := range nw.pkgs[k].advs {
				if adv.covers(v) && d.open[adv.id] == nil {
					return nil, invalid("snapshot misses an exposure")
				}
			}
		}
	}
	for _, sp := range doc.Plans {
		if sp.Day < 0 || sp.Slots < 0 || sp.Slots > MaxSlots || sp.Upgrades == nil {
			return nil, invalid("snapshot plan")
		}
		if _, dup := nw.plans[sp.Day]; dup {
			return nil, invalid("snapshot plan twice")
		}
		p := Plan{Day: sp.Day, Slots: sp.Slots, Upgrades: []Upgrade{}}
		for _, u := range sp.Upgrades {
			if _, _, err := parsePackage(u.Ecosystem, u.Package, u.Version); err != nil || nw.deps[u.Deployment] == nil {
				return nil, invalid("snapshot upgrade")
			}
			p.Upgrades = append(p.Upgrades, Upgrade{u.Deployment, u.Ecosystem, u.Package, u.Version})
		}
		if SlotsTaken(p.Upgrades) > sp.Slots {
			return nil, invalid("snapshot plan over its slots")
		}
		nw.plans[sp.Day] = p
		nw.planDays = append(nw.planDays, sp.Day)
	}
	return nw, nil
}

// doc2 is the stage-2 engine's document: current state only, releases without requires.
type doc2 struct {
	Format      string `json:"format"`
	Deployments []struct {
		ID          string       `json:"deployment_id"`
		Team        string       `json:"team_id"`
		Criticality int          `json:"criticality"`
		Windows     []int        `json:"windows"`
		Packages    []snapPkgVer `json:"packages"`
		LastScanDay *int         `json:"last_scan_day"`
	} `json:"deployments"`
	Releases   []snapYank   `json:"releases"` // same fields as a yank: ecosystem, package, version, day
	Yanks      []snapYank   `json:"yanks"`
	Freezes    []snapFreeze `json:"freezes"`
	Advisories []snapAdv    `json:"advisories"`
	Exposures  []struct {
		Deployment string `json:"deployment_id"`
		Advisory   string `json:"advisory_id"`
		Version    string `json:"version"`
		OpenedDay  int    `json:"opened_day"`
		FixBy      int    `json:"fix_by"`
	} `json:"exposures"`
	Plans []snapPlan `json:"plans"`
}

// upgrade restates a stage-2 document as format 3: each deployment's state is its only
// history, releases require nothing. Nil lists stay nil so build refuses them.
func (old doc2) upgrade() snapDoc {
	doc := snapDoc{Format: snapshotFormat, Yanks: old.Yanks, Freezes: old.Freezes,
		Advisories: old.Advisories, Plans: old.Plans}
	if old.Deployments != nil {
		doc.Deployments = []snapDep{}
	}
	for _, d := range old.Deployments {
		sd := snapDep{ID: d.ID, Team: d.Team, Settings: []snapSetting{{0, d.Criticality, d.Windows}}, Scans: []snapScan{}}
		switch {
		case d.Packages == nil:
			sd.Scans = nil
		case d.LastScanDay != nil:
			sd.Scans = append(sd.Scans, snapScan{*d.LastScanDay, d.Packages})
		case len(d.Packages) > 0:
			sd.Scans = nil // packages without a scan
		}
		doc.Deployments = append(doc.Deployments, sd)
	}
	if old.Releases != nil {
		doc.Releases = []snapRelease{}
	}
	for _, r := range old.Releases {
		doc.Releases = append(doc.Releases, snapRelease{r.Ecosystem, r.Package, r.Version, r.Day, []snapReq{}})
	}
	if old.Exposures != nil {
		doc.Exposures = []snapExp{}
	}
	for _, e := range old.Exposures {
		doc.Exposures = append(doc.Exposures, snapExp{e.Deployment, e.Advisory, e.Version, e.OpenedDay, e.FixBy, nil})
	}
	return doc
}

// doc1 is the stage-1 engine's document: no ecosystems, yanks or freezes.
type doc1 struct {
	Format      string `json:"format"`
	Deployments []struct {
		ID          string `json:"deployment_id"`
		Team        string `json:"team_id"`
		Criticality int    `json:"criticality"`
		Windows     []int  `json:"windows"`
		Packages    []struct {
			Package string `json:"package"`
			Version string `json:"version"`
		} `json:"packages"`
		LastScanDay *int `json:"last_scan_day"`
	} `json:"deployments"`
	Releases []struct {
		Package string `json:"package"`
		Version string `json:"version"`
		Day     int    `json:"day"`
	} `json:"releases"`
	Advisories []struct {
		ID           string      `json:"advisory_id"`
		Package      string      `json:"package"`
		Ranges       []snapRange `json:"ranges"`
		Severity     int         `json:"severity"`
		Likelihood   int         `json:"likelihood"`
		PublishedDay int         `json:"published_day"`
		ExploitedDay *int        `json:"exploited_day"`
	} `json:"advisories"`
	Exposures []struct {
		Deployment string `json:"deployment_id"`
		Advisory   string `json:"advisory_id"`
		Version    string `json:"version"`
		OpenedDay  int    `json:"opened_day"`
		FixBy      int    `json:"fix_by"`
	} `json:"exposures"`
	Plans []struct {
		Day      int `json:"day"`
		Slots    int `json:"slots"`
		Upgrades []struct {
			Deployment string `json:"deployment_id"`
			Package    string `json:"package"`
			Version    string `json:"version"`
		} `json:"upgrades"`
	} `json:"plans"`
}

// upgrade restates a stage-1 document as stage 2, every package plain.
func (old doc1) upgrade() doc2 {
	doc := doc2{Format: format2, Yanks: []snapYank{}, Freezes: []snapFreeze{}, Exposures: old.Exposures}
	if old.Deployments != nil {
		doc.Deployments = make([]struct {
			ID          string       `json:"deployment_id"`
			Team        string       `json:"team_id"`
			Criticality int          `json:"criticality"`
			Windows     []int        `json:"windows"`
			Packages    []snapPkgVer `json:"packages"`
			LastScanDay *int         `json:"last_scan_day"`
		}, len(old.Deployments))
	}
	for i, d := range old.Deployments {
		nd := &doc.Deployments[i]
		nd.ID, nd.Team, nd.Criticality, nd.Windows, nd.LastScanDay = d.ID, d.Team, d.Criticality, d.Windows, d.LastScanDay
		if d.Packages != nil {
			nd.Packages = []snapPkgVer{}
		}
		for _, p := range d.Packages {
			nd.Packages = append(nd.Packages, snapPkgVer{Plain, p.Package, p.Version})
		}
	}
	if old.Releases != nil {
		doc.Releases = []snapYank{}
	}
	for _, r := range old.Releases {
		doc.Releases = append(doc.Releases, snapYank{Plain, r.Package, r.Version, r.Day})
	}
	if old.Advisories != nil {
		doc.Advisories = []snapAdv{}
	}
	for _, a := range old.Advisories {
		doc.Advisories = append(doc.Advisories, snapAdv{a.ID, Plain, a.Package, a.Ranges, a.Severity,
			a.Likelihood, a.PublishedDay, a.ExploitedDay})
	}
	if old.Plans != nil {
		doc.Plans = []snapPlan{}
	}
	for _, p := range old.Plans {
		sp := snapPlan{Day: p.Day, Slots: p.Slots}
		if p.Upgrades != nil {
			sp.Upgrades = []snapUpgrade{}
		}
		for _, u := range p.Upgrades {
			sp.Upgrades = append(sp.Upgrades, snapUpgrade{u.Deployment, Plain, u.Package, u.Version})
		}
		doc.Plans = append(doc.Plans, sp)
	}
	return doc
}
