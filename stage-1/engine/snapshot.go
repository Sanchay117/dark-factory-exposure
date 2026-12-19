package engine

import (
	"bytes"
	"encoding/json"
	"io"
)

const snapshotFormat = "exposure-engine/1"

type snapDoc struct {
	Format      string        `json:"format"`
	Deployments []snapDep     `json:"deployments"`
	Releases    []snapRelease `json:"releases"`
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
	Package string `json:"package"`
	Version string `json:"version"`
}

type snapRelease struct {
	Package string `json:"package"`
	Version string `json:"version"`
	Day     int    `json:"day"`
}

type snapRange struct {
	Introduced *string `json:"introduced"`
	Fixed      *string `json:"fixed"`
}

type snapAdv struct {
	ID           string      `json:"advisory_id"`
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
	Package    string `json:"package"`
	Version    string `json:"version"`
}

// Export returns the whole domain state as a JSON document that Import restores.
func (w *World) Export() ([]byte, error) {
	doc := snapDoc{Format: snapshotFormat, Deployments: []snapDep{}, Releases: []snapRelease{},
		Advisories: []snapAdv{}, Exposures: []snapExp{}, Plans: []snapPlan{}}
	for _, id := range w.depOrder {
		d := w.deps[id]
		pub := d.public()
		sd := snapDep{ID: d.id, Team: d.team, Criticality: d.crit, Windows: pub.Windows,
			Packages: []snapPkgVer{}, LastScanDay: pub.LastScanDay}
		for _, pv := range pub.Packages {
			sd.Packages = append(sd.Packages, snapPkgVer{pv.Package, pv.Version})
		}
		doc.Deployments = append(doc.Deployments, sd)
		for _, advID := range sortedKeys(d.open) {
			e := d.open[advID]
			doc.Exposures = append(doc.Exposures, snapExp{d.id, advID, e.version.String(), e.opened, e.fixBy})
		}
	}
	for _, r := range w.releases {
		doc.Releases = append(doc.Releases, snapRelease{r.Package, r.Version, r.Day})
	}
	for _, id := range w.advOrder {
		a := w.advs[id].public()
		sa := snapAdv{ID: a.AdvisoryID, Package: a.Package, Severity: a.Severity,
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
			sp.Upgrades = append(sp.Upgrades, snapUpgrade{u.DeploymentID, u.Package, u.Version})
		}
		doc.Plans = append(doc.Plans, sp)
	}
	return json.Marshal(doc)
}

// Import replaces the state with an exported document after checking it strictly; on any
// error the state is unchanged.
func (w *World) Import(b []byte) *Err {
	var doc snapDoc
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return invalid("not an engine snapshot")
	}
	if _, err := dec.Token(); err != io.EOF {
		return invalid("trailing data after the snapshot")
	}
	if doc.Format != snapshotFormat || doc.Deployments == nil || doc.Releases == nil ||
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
	nw := New()
	inits := make([]DeploymentInit, 0, len(doc.Deployments))
	for _, d := range doc.Deployments {
		inits = append(inits, DeploymentInit{d.ID, d.Team, d.Criticality, d.Windows})
	}
	if err := nw.Reset(inits); err != nil {
		return nil, err
	}
	for _, r := range doc.Releases {
		if _, err := nw.AddRelease(r.Package, r.Version, r.Day); err != nil {
			return nil, invalid("snapshot release: " + err.Msg)
		}
	}
	for _, sa := range doc.Advisories {
		a := Advisory{AdvisoryID: sa.ID, Package: sa.Package, Severity: sa.Severity,
			Likelihood: sa.Likelihood, PublishedDay: sa.PublishedDay}
		for _, r := range sa.Ranges {
			a.Ranges = append(a.Ranges, RangeWire{r.Introduced, r.Fixed})
		}
		adv, err := parseAdvisory(a)
		if err != nil {
			return nil, err
		}
		for i, r := range a.Ranges { // the snapshot must hold canonical spellings
			if !sameStr(r.Introduced, adv.wire[i].Introduced) || !sameStr(r.Fixed, adv.wire[i].Fixed) {
				return nil, invalid("snapshot range spelling")
			}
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
		prev := ""
		for i, pv := range sd.Packages {
			v, ok := ParseVersion(pv.Version)
			p := nw.pkgs[pv.Package]
			if !ok || v.String() != pv.Version || p == nil || !p.released(v) ||
				(i > 0 && pv.Package <= prev) {
				return nil, invalid("snapshot packages")
			}
			prev = pv.Package
			d.pkgs[pv.Package] = v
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
		v, runs := d.pkgs[adv.pkg]
		if !runs || v.String() != se.Version || !adv.covers(v) || se.OpenedDay < 0 ||
			se.FixBy != FixBy(se.OpenedDay, adv.sev) {
			return nil, invalid("snapshot exposure")
		}
		d.open[adv.id] = &exposure{adv: adv, pkg: adv.pkg, version: v, opened: se.OpenedDay, fixBy: se.FixBy}
	}
	for _, d := range nw.deps { // every exposure that holds must be open
		for name, v := range d.pkgs {
			for _, adv := range nw.pkgs[name].advs {
				if adv.covers(v) && d.open[adv.id] == nil {
					return nil, invalid("snapshot misses an exposure")
				}
			}
		}
	}
	for _, sp := range doc.Plans {
		if sp.Day < 0 || sp.Slots < 0 || sp.Slots > MaxSlots || sp.Upgrades == nil ||
			len(sp.Upgrades) > sp.Slots {
			return nil, invalid("snapshot plan")
		}
		if _, dup := nw.plans[sp.Day]; dup {
			return nil, invalid("snapshot plan twice")
		}
		p := Plan{Day: sp.Day, Slots: sp.Slots, Upgrades: []Upgrade{}}
		for _, u := range sp.Upgrades {
			v, ok := ParseVersion(u.Version)
			if nw.deps[u.Deployment] == nil || !ValidPackage(u.Package) || !ok || v.String() != u.Version {
				return nil, invalid("snapshot upgrade")
			}
			p.Upgrades = append(p.Upgrades, Upgrade{u.Deployment, u.Package, u.Version})
		}
		nw.plans[sp.Day] = p
		nw.planDays = append(nw.planDays, sp.Day)
	}
	return nw, nil
}

func sameStr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
