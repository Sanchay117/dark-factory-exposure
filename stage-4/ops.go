package main

import (
	"encoding/json"
	"net/http"

	"exposure/engine"
)

// opDef describes one state-changing endpoint: who may call it, how its body is checked
// (parse, no state needed) and what it does to the state (apply, under the write lock).
type opDef struct {
	name   string
	roles  []string
	exists func(st *state, id string) bool // path id check, nil when the path has no id
	// visible is a state check run after the stale-time check, for ids the body names (404)
	visible func(st *state, caller string, p any) bool
	parse   func(o object) (p any, day int, ok bool)
	apply   func(st *state, id string, p any, day int) (int, []byte)
}

var errStatus = map[string]int{
	"validation_failed":     http.StatusUnprocessableEntity,
	"not_found":             http.StatusNotFound,
	"already_released":      http.StatusConflict,
	"already_exists":        http.StatusConflict,
	"already_exploited":     http.StatusConflict,
	"unknown_release":       http.StatusConflict,
	"already_planned":       http.StatusConflict,
	"already_yanked":        http.StatusConflict,
	"token_taken":           http.StatusConflict,
	"stale_time":            http.StatusConflict,
	"idempotency_key_reuse": http.StatusConflict,
	"unauthenticated":       http.StatusUnauthorized,
	"forbidden":             http.StatusForbidden,
}

type errBody struct {
	Error errDetail `json:"error"`
}

type errDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func failure(code, msg string) (int, []byte) {
	status, ok := errStatus[code]
	if !ok {
		status = http.StatusInternalServerError
	}
	return status, marshal(errBody{errDetail{code, msg}})
}

func fromEngine(e *engine.Err) (int, []byte) { return failure(e.Code, e.Msg) }

var ops = map[string]*opDef{}

func init() {
	for _, op := range []*opDef{releaseOp, advisoryOp, exploitedOp, scanOp, changeOp, tokenOp, planOp, yankOp, freezeOp} {
		ops[op.name] = op
	}
}

// ---- wire shapes ------------------------------------------------------------------------

type rangeW struct {
	Introduced *string `json:"introduced"`
	Fixed      *string `json:"fixed"`
}

type advisoryW struct {
	AdvisoryID   string   `json:"advisory_id"`
	Ecosystem    string   `json:"ecosystem"`
	Package      string   `json:"package"`
	Ranges       []rangeW `json:"ranges"`
	Severity     int      `json:"severity"`
	Likelihood   int      `json:"likelihood"`
	PublishedDay int      `json:"published_day"`
	ExploitedDay *int     `json:"exploited_day"`
}

func toAdvisory(a engine.Advisory) advisoryW {
	rs := make([]rangeW, 0, len(a.Ranges))
	for _, r := range a.Ranges {
		rs = append(rs, rangeW{r.Introduced, r.Fixed})
	}
	return advisoryW{a.AdvisoryID, a.Ecosystem, a.Package, rs, a.Severity, a.Likelihood, a.PublishedDay, a.ExploitedDay}
}

type pkgW struct {
	Ecosystem string `json:"ecosystem"`
	Package   string `json:"package"`
	Version   string `json:"version"`
}

type deploymentW struct {
	DeploymentID string `json:"deployment_id"`
	TeamID       string `json:"team_id"`
	Criticality  int    `json:"criticality"`
	Windows      []int  `json:"windows"`
	Packages     []pkgW `json:"packages"`
	LastScanDay  *int   `json:"last_scan_day"`
}

func toDeployment(d engine.Deployment) deploymentW {
	pk := make([]pkgW, 0, len(d.Packages))
	for _, p := range d.Packages {
		pk = append(pk, pkgW{p.Ecosystem, p.Package, p.Version})
	}
	ws := d.Windows
	if ws == nil {
		ws = []int{}
	}
	return deploymentW{d.DeploymentID, d.TeamID, d.Criticality, ws, pk, d.LastScanDay}
}

type exposureW struct {
	DeploymentID string   `json:"deployment_id"`
	AdvisoryID   string   `json:"advisory_id"`
	Ecosystem    string   `json:"ecosystem"`
	Package      string   `json:"package"`
	Version      string   `json:"version"`
	OpenedDay    int      `json:"opened_day"`
	FixBy        int      `json:"fix_by"`
	Exploited    bool     `json:"exploited"`
	Overdue      bool     `json:"overdue"`
	Via          []string `json:"via"`
}

func toExposure(e engine.Exposure) exposureW {
	via := e.Via
	if via == nil {
		via = []string{}
	}
	return exposureW{e.DeploymentID, e.AdvisoryID, e.Ecosystem, e.Package, e.Version, e.OpenedDay, e.FixBy, e.Exploited, e.Overdue, via}
}

type upgradeW struct {
	DeploymentID string `json:"deployment_id"`
	Ecosystem    string `json:"ecosystem"`
	Package      string `json:"package"`
	Version      string `json:"version"`
}

type planW struct {
	Day      int        `json:"day"`
	Slots    int        `json:"slots"`
	Upgrades []upgradeW `json:"upgrades"`
}

// ---- releases ---------------------------------------------------------------------------

type releaseW struct {
	Ecosystem string `json:"ecosystem"`
	Package   string `json:"package"`
	Version   string `json:"version"`
	Day       int    `json:"day"`
}

type releaseReq struct {
	eco, pkg, version string
	requires          []engine.Requirement
}

type requireW struct {
	Package string `json:"package"`
	Range   rangeW `json:"range"`
}

type releaseRecW struct {
	Ecosystem string     `json:"ecosystem"`
	Package   string     `json:"package"`
	Version   string     `json:"version"`
	Day       int        `json:"day"`
	Requires  []requireW `json:"requires"`
}

func toReleaseRec(r engine.Release) releaseRecW {
	rs := make([]requireW, 0, len(r.Requires))
	for _, q := range r.Requires {
		rs = append(rs, requireW{q.Package, rangeW{q.Range.Introduced, q.Range.Fixed}})
	}
	return releaseRecW{r.Ecosystem, r.Package, r.Version, r.Day, rs}
}

// parseRequires checks a release's "requires": at most 10 requirements, each exactly a package
// of the release's ecosystem (not its own, at most once) and a range of that ecosystem's versions.
func parseRequires(eco, own string, raw json.RawMessage) ([]engine.Requirement, bool) {
	arr, ok := asArray(raw)
	if !ok || len(arr) > 10 {
		return nil, false
	}
	seen := make(map[string]bool, len(arr))
	out := make([]engine.Requirement, 0, len(arr))
	for _, item := range arr {
		ro, ok := asObject(item)
		if !ok || !ro.onlyKeys([]string{"package", "range"}) {
			return nil, false
		}
		name, ok := ro.pkg("package")
		if !ok || name == own || seen[name] {
			return nil, false
		}
		seen[name] = true
		rg, ok := asObject(ro["range"])
		if !ok || !rg.onlyKeys([]string{"introduced", "fixed"}) {
			return nil, false
		}
		intro, ok1 := nullableVersion(eco, rg["introduced"])
		fixed, ok2 := nullableVersion(eco, rg["fixed"])
		if !ok1 || !ok2 {
			return nil, false
		}
		if _, ok := engine.ParseRange(eco, intro, fixed); !ok {
			return nil, false
		}
		out = append(out, engine.Requirement{Package: name, Range: engine.RangeWire{Introduced: intro, Fixed: fixed}})
	}
	return out, true
}

var releaseOp = &opDef{
	name:  "release",
	roles: []string{"feed"},
	parse: func(o object) (any, int, bool) {
		if !o.onlyKeys([]string{"package", "version", "day"}, "ecosystem", "requires") {
			return nil, 0, false
		}
		eco, ok0 := o.ecosystem()
		pkg, ok1 := o.pkg("package")
		ver, ok2 := o.str("version")
		day, ok3 := o.intIn("day", 0, maxDay)
		if !ok0 || !ok1 || !ok2 || !ok3 {
			return nil, 0, false
		}
		if _, ok := engine.ParseVersion(eco, ver); !ok {
			return nil, 0, false
		}
		var requires []engine.Requirement
		if raw, has := o["requires"]; has {
			var ok bool
			if requires, ok = parseRequires(eco, pkg, raw); !ok {
				return nil, 0, false
			}
		}
		return releaseReq{eco: eco, pkg: pkg, version: ver, requires: requires}, day, true
	},
	apply: func(st *state, _ string, p any, day int) (int, []byte) {
		r := p.(releaseReq)
		rel, err := st.w.AddRelease(r.eco, r.pkg, r.version, day, r.requires)
		if err != nil {
			return fromEngine(err)
		}
		return 201, marshal(map[string]any{"release": toReleaseRec(rel)})
	},
}

// ---- advisories -------------------------------------------------------------------------

var advisoryOp = &opDef{
	name:  "advisory",
	roles: []string{"feed"},
	parse: func(o object) (any, int, bool) {
		if !o.onlyKeys([]string{"advisory_id", "package", "ranges", "severity", "likelihood", "day"}, "ecosystem") {
			return nil, 0, false
		}
		eco, ok0 := o.ecosystem()
		id, ok1 := o.id("advisory_id")
		pkg, ok2 := o.pkg("package")
		sev, ok3 := o.intIn("severity", 0, 100)
		lik, ok4 := o.intIn("likelihood", 0, 1000)
		day, ok5 := o.intIn("day", 0, maxDay)
		if !ok0 || !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
			return nil, 0, false
		}
		arr, ok := asArray(o["ranges"])
		if !ok || len(arr) < 1 || len(arr) > 10 {
			return nil, 0, false
		}
		ranges := make([]engine.RangeWire, 0, len(arr))
		for _, raw := range arr {
			ro, ok := asObject(raw)
			if !ok || !ro.onlyKeys([]string{"introduced", "fixed"}) {
				return nil, 0, false
			}
			intro, ok1 := nullableVersion(eco, ro["introduced"])
			fixed, ok2 := nullableVersion(eco, ro["fixed"])
			if !ok1 || !ok2 {
				return nil, 0, false
			}
			if _, ok := engine.ParseRange(eco, intro, fixed); !ok {
				return nil, 0, false
			}
			ranges = append(ranges, engine.RangeWire{Introduced: intro, Fixed: fixed})
		}
		return engine.Advisory{AdvisoryID: id, Ecosystem: eco, Package: pkg, Ranges: ranges, Severity: sev,
			Likelihood: lik, PublishedDay: day}, day, true
	},
	apply: func(st *state, _ string, p any, day int) (int, []byte) {
		a, err := st.w.AddAdvisory(p.(engine.Advisory))
		if err != nil {
			return fromEngine(err)
		}
		return 201, marshal(map[string]any{"advisory": toAdvisory(a)})
	},
}

func nullableVersion(eco string, raw json.RawMessage) (*string, bool) {
	if isNull(raw) {
		return nil, true
	}
	s, ok := asString(raw)
	if !ok {
		return nil, false
	}
	if _, ok := engine.ParseVersion(eco, s); !ok {
		return nil, false
	}
	return &s, true
}

var exploitedOp = &opDef{
	name:  "exploited",
	roles: []string{"feed"},
	exists: func(st *state, id string) bool {
		_, err := st.w.GetAdvisory(id)
		return err == nil
	},
	parse: func(o object) (any, int, bool) {
		if !o.onlyKeys([]string{"day"}) {
			return nil, 0, false
		}
		day, ok := o.intIn("day", 0, maxDay)
		return nil, day, ok
	},
	apply: func(st *state, id string, _ any, day int) (int, []byte) {
		a, err := st.w.MarkExploited(id, day)
		if err != nil {
			return fromEngine(err)
		}
		return 200, marshal(map[string]any{"advisory": toAdvisory(a)})
	},
}

// ---- scans and changes ------------------------------------------------------------------

func deploymentExists(st *state, id string) bool {
	_, ok := st.w.TeamOf(id)
	return ok
}

var scanOp = &opDef{
	name:   "scan",
	roles:  []string{"scanner"},
	exists: deploymentExists,
	parse: func(o object) (any, int, bool) {
		if !o.onlyKeys([]string{"day", "packages"}) {
			return nil, 0, false
		}
		day, ok := o.intIn("day", 0, maxDay)
		arr, ok2 := asArray(o["packages"])
		if !ok || !ok2 {
			return nil, 0, false
		}
		seen := make(map[string]bool, len(arr))
		pkgs := make([]engine.PkgVer, 0, len(arr))
		for _, raw := range arr {
			po, ok := asObject(raw)
			if !ok || !po.onlyKeys([]string{"package", "version"}, "ecosystem") {
				return nil, 0, false
			}
			eco, ok0 := po.ecosystem()
			name, ok1 := po.pkg("package")
			ver, ok2 := po.str("version")
			if !ok0 || !ok1 || !ok2 || seen[eco+"/"+name] {
				return nil, 0, false
			}
			if _, ok := engine.ParseVersion(eco, ver); !ok {
				return nil, 0, false
			}
			seen[eco+"/"+name] = true
			pkgs = append(pkgs, engine.PkgVer{Ecosystem: eco, Package: name, Version: ver})
		}
		return pkgs, day, true
	},
	apply: func(st *state, id string, p any, day int) (int, []byte) {
		d, err := st.w.ApplyScan(id, day, p.([]engine.PkgVer))
		if err != nil {
			return fromEngine(err)
		}
		return 200, marshal(map[string]any{"deployment": toDeployment(d)})
	},
}

type changeReq struct {
	crit    *int
	windows []int
}

func parseWindows(raw json.RawMessage) ([]int, bool) {
	arr, ok := asArray(raw)
	if !ok || len(arr) == 0 || len(arr) > 7 {
		return nil, false
	}
	seen := make(map[int]bool, len(arr))
	out := make([]int, 0, len(arr))
	for _, r := range arr {
		n, ok := asInt(r)
		if !ok || n < 0 || n > 6 || seen[n] {
			return nil, false
		}
		seen[n] = true
		out = append(out, n)
	}
	return out, true
}

var changeOp = &opDef{
	name:   "change",
	roles:  []string{"ops"},
	exists: deploymentExists,
	parse: func(o object) (any, int, bool) {
		if !o.onlyKeys([]string{"day"}, "criticality", "windows") {
			return nil, 0, false
		}
		day, ok := o.intIn("day", 0, maxDay)
		if !ok {
			return nil, 0, false
		}
		var req changeReq
		if _, has := o["criticality"]; has {
			c, ok := o.intIn("criticality", 1, 5)
			if !ok {
				return nil, 0, false
			}
			req.crit = &c
		}
		if raw, has := o["windows"]; has {
			ws, ok := parseWindows(raw)
			if !ok {
				return nil, 0, false
			}
			req.windows = ws
		}
		if req.crit == nil && req.windows == nil {
			return nil, 0, false
		}
		return req, day, true
	},
	apply: func(st *state, id string, p any, day int) (int, []byte) {
		r := p.(changeReq)
		d, err := st.w.ApplyChange(id, day, r.crit, r.windows)
		if err != nil {
			return fromEngine(err)
		}
		return 200, marshal(map[string]any{"deployment": toDeployment(d)})
	},
}

// ---- tokens -----------------------------------------------------------------------------

type tokenReq struct{ role, team, token string }

var tokenOp = &opDef{
	name:  "token",
	roles: []string{"ops"},
	parse: func(o object) (any, int, bool) {
		if !o.onlyKeys([]string{"token", "day"}, "role", "team_id") {
			return nil, 0, false
		}
		_, hasRole := o["role"]
		_, hasTeam := o["team_id"]
		if hasRole == hasTeam {
			return nil, 0, false
		}
		token, ok1 := o.str("token")
		day, ok2 := o.intIn("day", 0, maxDay)
		if !ok1 || !ok2 || token == "" {
			return nil, 0, false
		}
		req := tokenReq{token: token}
		if hasRole {
			role, ok := o.str("role")
			if !ok || (role != "feed" && role != "scanner") {
				return nil, 0, false
			}
			req.role = role
		} else {
			team, ok := o.id("team_id")
			if !ok {
				return nil, 0, false
			}
			req.team = team
		}
		return req, day, true
	},
	apply: func(st *state, _ string, p any, day int) (int, []byte) {
		r := p.(tokenReq)
		caller := r.role
		who := map[string]any{"role": r.role, "day": day}
		if r.team != "" {
			if !st.teams[r.team] {
				return failure("not_found", "no such team")
			}
			caller = "team:" + r.team
			who = map[string]any{"team_id": r.team, "day": day}
		}
		if st.held[r.token] {
			return failure("token_taken", "token is or was held by a caller")
		}
		delete(st.byToken, st.tokenOf[caller])
		st.tokenOf[caller] = r.token
		st.byToken[r.token] = caller
		st.held[r.token] = true
		return 200, marshal(map[string]any{"token": who})
	},
}

// ---- plans ------------------------------------------------------------------------------

type planReq struct{ slots int }

var planOp = &opDef{
	name:  "plan",
	roles: []string{"ops"},
	parse: func(o object) (any, int, bool) {
		if !o.onlyKeys([]string{"day", "slots"}) {
			return nil, 0, false
		}
		day, ok1 := o.intIn("day", 0, maxDay)
		slots, ok2 := o.intIn("slots", 0, 1000)
		if !ok1 || !ok2 {
			return nil, 0, false
		}
		return planReq{slots}, day, true
	},
	apply: func(st *state, _ string, p any, day int) (int, []byte) {
		plan, err := st.w.Plan(day, p.(planReq).slots)
		if err != nil {
			return fromEngine(err)
		}
		ups := make([]upgradeW, 0, len(plan.Upgrades))
		for _, u := range plan.Upgrades {
			ups = append(ups, upgradeW{u.DeploymentID, u.Ecosystem, u.Package, u.Version})
		}
		return 201, marshal(map[string]any{"plan": planW{plan.Day, plan.Slots, ups}})
	},
}

// ---- yanks ------------------------------------------------------------------------------

var yankOp = &opDef{
	name:  "yank",
	roles: []string{"feed"},
	parse: func(o object) (any, int, bool) {
		if !o.onlyKeys([]string{"package", "version", "day"}, "ecosystem") {
			return nil, 0, false
		}
		eco, ok0 := o.ecosystem()
		pkg, ok1 := o.pkg("package")
		ver, ok2 := o.str("version")
		day, ok3 := o.intIn("day", 0, maxDay)
		if !ok0 || !ok1 || !ok2 || !ok3 {
			return nil, 0, false
		}
		if _, ok := engine.ParseVersion(eco, ver); !ok {
			return nil, 0, false
		}
		return releaseReq{eco: eco, pkg: pkg, version: ver}, day, true
	},
	apply: func(st *state, _ string, p any, day int) (int, []byte) {
		r := p.(releaseReq)
		rel, err := st.w.AddYank(r.eco, r.pkg, r.version, day)
		if err != nil {
			return fromEngine(err)
		}
		// the answer names the release as it was released, on the day of the yank
		return 200, marshal(map[string]any{"yank": releaseW{rel.Ecosystem, rel.Package, rel.Version, day}})
	},
}

// ---- freezes ----------------------------------------------------------------------------

type freezeW struct {
	DeploymentID string `json:"deployment_id"`
	From         int    `json:"from"`
	Until        int    `json:"until"`
	Day          int    `json:"day"`
}

type freezeBody struct {
	deployment  string
	from, until int
}

var freezeOp = &opDef{
	name:  "freeze",
	roles: []string{"team", "ops"},
	// an unknown deployment, or another team's to a team, is a state refusal: 404
	visible: func(st *state, caller string, p any) bool {
		team, found := st.w.TeamOf(p.(freezeBody).deployment)
		return found && (kindOf(caller) != "team" || "team:"+team == caller)
	},
	parse: func(o object) (any, int, bool) {
		if !o.onlyKeys([]string{"deployment_id", "from", "until", "day"}) {
			return nil, 0, false
		}
		id, ok0 := o.id("deployment_id")
		day, ok1 := o.intIn("day", 0, maxDay)
		from, ok2 := o.intIn("from", 0, maxDay)
		until, ok3 := o.intIn("until", 0, maxDay)
		if !ok0 || !ok1 || !ok2 || !ok3 || from < day || until < from {
			return nil, 0, false
		}
		return freezeBody{id, from, until}, day, true
	},
	apply: func(st *state, _ string, p any, day int) (int, []byte) {
		f := p.(freezeBody)
		fr, err := st.w.AddFreeze(f.deployment, f.from, f.until, day)
		if err != nil {
			return fromEngine(err)
		}
		return 201, marshal(map[string]any{"freeze": freezeW{fr.DeploymentID, fr.From, fr.Until, day}})
	},
}
