package engine

import (
	"bytes"
	"encoding/json"
	"io"
)

const (
	snapshotFormat = "exposure-engine/2"
	legacyFormat   = "exposure-engine/1" // what the stage-1 engine exported
)

type snapDoc struct {
	Format      string        `json:"format"`
	Deployments []snapDep     `json:"deployments"`
	Releases    []snapRelease `json:"releases"`
	Yanks       []snapRelease `json:"yanks"`
	Freezes     []snapFreeze  `json:"freezes"`
	Advisories  []snapAdv     `json:"advisories"`
	Exposures   []snapExp     `json:"exposures"`
	Plans       []snapPlan    `json:"plans"`
}

type snapDep struct {
	ID          string       `json:"deployment_id"`
	Team        string       `json:"team_id"`
	Criticality int          `json:"criticality"`
	Windows     []int        `json:"windows"`
	Packages    []snapPkgVer `json:"packages"`
	LastScanDay *int         `json:"last_scan_day"`
}

type snapPkgVer struct {
	Ecosystem string `json:"ecosystem"`
	Package   string `json:"package"`
	Version   string `json:"version"`
}

type snapRelease struct {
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

type snapExp struct {
	Deployment string `json:"deployment_id"`
	Advisory   string `json:"advisory_id"`
	Version    string `json:"version"`
	OpenedDay  int    `json:"opened_day"`
	FixBy      int    `json:"fix_by"`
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

// Export returns the whole domain state as a JSON document that Import restores.
func (w *World) Export() ([]byte, error) {
	doc := snapDoc{Format: snapshotFormat, Deployments: []snapDep{}, Releases: []snapRelease{},
		Yanks: []snapRelease{}, Freezes: []snapFreeze{}, Advisories: []snapAdv{},
		Exposures: []snapExp{}, Plans: []snapPlan{}}
	for _, id := range w.depOrder {
		d := w.deps[id]
		pub := d.public()
		sd := snapDep{ID: d.id, Team: d.team, Criticality: d.crit, Windows: pub.Windows,
			Packages: []snapPkgVer{}, LastScanDay: pub.LastScanDay}
		for _, pv := range pub.Packages {
			sd.Packages = append(sd.Packages, snapPkgVer{pv.Ecosystem, pv.Package, pv.Version})
		}
		doc.Deployments = append(doc.Deployments, sd)
		for _, advID := range sortedKeys(d.open) {
			e := d.open[advID]
			doc.Exposures = append(doc.Exposures, snapExp{d.id, advID, e.version.text, e.opened, e.fixBy})
		}
	}
	for _, r := range w.releases {
		doc.Releases = append(doc.Releases, snapRelease{r.key.eco, r.key.name, r.v.text, r.day})
	}
	for _, r := range w.yanks {
		doc.Yanks = append(doc.Yanks, snapRelease{r.key.eco, r.key.name, r.v.text, r.yankDay})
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

// Import replaces the state with a document Export wrote, or one the stage-1 engine wrote
// (every package plain), after checking it strictly; on any error the state is unchanged.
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
		if !strictDecode(b, &doc) || doc.Yanks == nil || doc.Freezes == nil {
			return invalid("not an engine snapshot")
		}
	case legacyFormat:
		var old legacyDoc
		if !strictDecode(b, &old) {
			return invalid("not a stage-1 engine snapshot")
		}
		doc = old.upgrade()
	default:
		return invalid("not an engine snapshot")
	}
	if doc.Deployments == nil || doc.Releases == nil || doc.Advisories == nil ||
		doc.Exposures == nil || doc.Plans == nil {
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
	nw := New()
	inits := make([]DeploymentInit, 0, len(doc.Deployments))
	for _, d := range doc.Deployments {
		inits = append(inits, DeploymentInit{d.ID, d.Team, d.Criticality, d.Windows})
	}
	if err := nw.Reset(inits); err != nil {
		return nil, err
	}
	for _, r := range doc.Releases {
		if _, err := nw.AddRelease(r.Ecosystem, r.Package, r.Version, r.Day); err != nil {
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
		if sd.Packages == nil {
			return nil, invalid("snapshot packages")
		}
		var prev pkgKey
		for i, pv := range sd.Packages {
			k, v, err := parsePackage(pv.Ecosystem, pv.Package, pv.Version)
			if err != nil {
				return nil, invalid("snapshot packages")
			}
			p := nw.pkgs[k]
			if p == nil || p.find(v) == nil || (i > 0 && !prev.less(k)) {
				return nil, invalid("snapshot packages")
			}
			prev = k
			d.pkgs[k] = v
		}
		if sd.LastScanDay != nil {
			if *sd.LastScanDay < 0 {
				return nil, invalid("snapshot last_scan_day")
			}
			s := *sd.LastScanDay
			d.lastScan = &s
		} else if len(sd.Packages) > 0 {
			return nil, invalid("snapshot packages without a scan")
		}
	}
	for _, se := range doc.Exposures {
		d := nw.deps[se.Deployment]
		adv := nw.advs[se.Advisory]
		if d == nil || adv == nil || d.open[se.Advisory] != nil {
			return nil, invalid("snapshot exposure")
		}
		v, runs := d.pkgs[adv.key]
		if !runs || v.text != se.Version || !adv.covers(v) || se.OpenedDay < 0 ||
			se.FixBy != FixBy(se.OpenedDay, adv.sev) {
			return nil, invalid("snapshot exposure")
		}
		d.open[adv.id] = &exposure{adv: adv, version: v, opened: se.OpenedDay, fixBy: se.FixBy}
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

// The stage-1 engine's document: the same shape with no ecosystems, yanks or freezes.
type legacyDoc struct {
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
	Exposures []snapExp `json:"exposures"`
	Plans     []struct {
		Day      int `json:"day"`
		Slots    int `json:"slots"`
		Upgrades []struct {
			Deployment string `json:"deployment_id"`
			Package    string `json:"package"`
			Version    string `json:"version"`
		} `json:"upgrades"`
	} `json:"plans"`
}

// upgrade restates a stage-1 document with every package in plain; nil lists stay nil so
// build refuses them.
func (old legacyDoc) upgrade() snapDoc {
	doc := snapDoc{Format: snapshotFormat, Yanks: []snapRelease{}, Freezes: []snapFreeze{},
		Exposures: old.Exposures}
	if old.Deployments != nil {
		doc.Deployments = []snapDep{}
	}
	for _, d := range old.Deployments {
		sd := snapDep{ID: d.ID, Team: d.Team, Criticality: d.Criticality, Windows: d.Windows,
			LastScanDay: d.LastScanDay}
		if d.Packages != nil {
			sd.Packages = []snapPkgVer{}
		}
		for _, p := range d.Packages {
			sd.Packages = append(sd.Packages, snapPkgVer{Plain, p.Package, p.Version})
		}
		doc.Deployments = append(doc.Deployments, sd)
	}
	if old.Releases != nil {
		doc.Releases = []snapRelease{}
	}
	for _, r := range old.Releases {
		doc.Releases = append(doc.Releases, snapRelease{Plain, r.Package, r.Version, r.Day})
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
