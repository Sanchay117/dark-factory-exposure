package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"exposure/engine"
)

const (
	maxBody      = 32 << 20
	maxKeyLength = 200
)

type server struct {
	mu   sync.RWMutex
	st   *store
	cur  *state
	page []byte // the dashboard
	csp  string
}

func newServer(st *store, cur *state) *server {
	page, csp := dashboardPage()
	return &server{st: st, cur: cur, page: page, csp: csp}
}

type reply struct {
	status int
	body   []byte
	seq    uint64 // the log position the answer depends on
	ctype  string // Content-Type, JSON when empty
	csp    string // Content-Security-Policy, for the dashboard
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rep := s.route(r)
	if rep.seq > 0 {
		if err := s.st.wait(rep.seq); err != nil {
			rep.status, rep.body = failure("internal_error", "storage failure")
		}
	}
	if rep.ctype != "" {
		w.Header().Set("Content-Type", rep.ctype)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if rep.csp != "" {
			w.Header().Set("Content-Security-Policy", rep.csp)
		}
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(rep.status)
	if rep.status != http.StatusNoContent {
		_, _ = w.Write(rep.body)
	}
}

func fail(code, msg string) reply {
	status, body := failure(code, msg)
	return reply{status: status, body: body}
}

func methodNotAllowed() reply {
	return reply{status: http.StatusMethodNotAllowed, body: marshal(errBody{errDetail{"method_not_allowed", "method not allowed"}})}
}

func (s *server) route(r *http.Request) reply {
	path := r.URL.Path
	switch path {
	case "/health":
		if r.Method != http.MethodGet {
			return methodNotAllowed()
		}
		return reply{status: 200, body: []byte(`{"status":"ok"}`)}
	case "/dashboard", "/dashboard/":
		if r.Method != http.MethodGet {
			return methodNotAllowed()
		}
		return reply{status: 200, body: s.page, ctype: "text/html; charset=utf-8", csp: s.csp}
	case "/_test/reset":
		if r.Method != http.MethodPost {
			return methodNotAllowed()
		}
		return s.testReset(r)
	case "/_test/import":
		if r.Method != http.MethodPost {
			return methodNotAllowed()
		}
		return s.testImport(r)
	case "/_test/export":
		if r.Method != http.MethodGet {
			return methodNotAllowed()
		}
		return s.testExport()
	}
	seg := strings.Split(strings.TrimPrefix(path, "/"), "/")
	post := func(op *opDef, id string) reply {
		if r.Method != http.MethodPost {
			return methodNotAllowed()
		}
		return s.mutate(r, op, id)
	}
	get := func(f func(*http.Request, string, string) reply, id string) reply {
		if r.Method != http.MethodGet {
			return methodNotAllowed()
		}
		return s.read(r, f, id)
	}
	switch {
	case path == "/releases":
		return post(releaseOp, "")
	case path == "/advisories":
		return post(advisoryOp, "")
	case path == "/plans":
		return post(planOp, "")
	case path == "/tokens":
		return post(tokenOp, "")
	case path == "/yanks":
		return post(yankOp, "")
	case path == "/freezes":
		return post(freezeOp, "")
	case path == "/exposures":
		return get(s.getExposures, "")
	case path == "/summary":
		return get(s.getSummary, "")
	case len(seg) == 2 && seg[0] == "advisories" && seg[1] != "":
		return get(s.getAdvisory, seg[1])
	case len(seg) == 3 && seg[0] == "advisories" && seg[2] == "exploited" && seg[1] != "":
		return post(exploitedOp, seg[1])
	case len(seg) == 2 && seg[0] == "deployments" && seg[1] != "":
		return get(s.getDeployment, seg[1])
	case len(seg) == 3 && seg[0] == "deployments" && seg[2] == "scans" && seg[1] != "":
		return post(scanOp, seg[1])
	case len(seg) == 3 && seg[0] == "deployments" && seg[2] == "changes" && seg[1] != "":
		return post(changeOp, seg[1])
	}
	return fail("not_found", "no such endpoint")
}

// ---- access -----------------------------------------------------------------------------

func bearer(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	if len(h) < 8 || !strings.EqualFold(h[:7], "bearer ") {
		return "", false
	}
	tok := strings.TrimSpace(h[7:])
	return tok, tok != ""
}

// authenticate returns the caller holding the request's token.
func (st *state) authenticate(r *http.Request) (string, bool) {
	tok, ok := bearer(r)
	if !ok {
		return "", false
	}
	caller, ok := st.byToken[tok]
	return caller, ok
}

func kindOf(caller string) string {
	if i := strings.IndexByte(caller, ':'); i >= 0 {
		return caller[:i]
	}
	return caller
}

func allowed(roles []string, caller string) bool {
	k := kindOf(caller)
	for _, r := range roles {
		if r == k {
			return true
		}
	}
	return false
}

// ---- state-changing requests --------------------------------------------------------------

type walRec struct {
	Caller string          `json:"c"`
	Key    string          `json:"k"`
	Op     string          `json:"o"`
	ID     string          `json:"i,omitempty"`
	Path   string          `json:"p"`
	Body   string          `json:"b"`
	Status int             `json:"s"`
	Resp   json.RawMessage `json:"r"`
}

func (s *server) mutate(r *http.Request, op *opDef, id string) reply {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	tooBig := len(body) > maxBody

	s.mu.Lock()
	st := s.cur
	caller, ok := st.authenticate(r)
	if !ok {
		s.mu.Unlock()
		return fail("unauthenticated", "missing or unknown token")
	}
	if !allowed(op.roles, caller) {
		s.mu.Unlock()
		return fail("forbidden", "token is not allowed to make this call")
	}
	if op.exists != nil && !op.exists(st, id) {
		s.mu.Unlock()
		return fail("not_found", "no such id")
	}
	key := r.Header.Get("Idempotency-Key")
	if len(key) < 1 || len(key) > maxKeyLength {
		s.mu.Unlock()
		return fail("validation_failed", "Idempotency-Key header must be 1 to 200 characters")
	}
	var parsed any
	var day int
	var canon string
	valid := err == nil && !tooBig
	if valid {
		var raw json.RawMessage
		var o object
		if raw, valid = parseJSON(body); valid {
			if o, valid = asObject(raw); valid {
				parsed, day, valid = op.parse(o)
				canon = canonical(raw)
			}
		}
	}
	if !valid {
		s.mu.Unlock()
		return fail("validation_failed", "invalid request body")
	}
	ik := idemKey{caller, key}
	if e, seen := st.idem[ik]; seen {
		seq := s.st.position()
		s.mu.Unlock()
		if e.path != r.URL.Path || e.body != canon {
			rep := fail("idempotency_key_reuse", "key was used for a different request")
			rep.seq = seq
			return rep
		}
		return reply{status: e.status, body: e.resp, seq: seq}
	}
	status, resp := st.execute(op, caller, id, parsed, day)
	st.idem[ik] = &idemEntry{path: r.URL.Path, body: canon, status: status, resp: resp}
	rec, _ := json.Marshal(walRec{caller, key, op.name, id, r.URL.Path, canon, status, resp})
	seq := s.st.append(rec)
	s.mu.Unlock()
	return reply{status: status, body: resp, seq: seq}
}

// execute applies a checked request: the stale-time check, then the state. The highest accepted
// day rises only with a 200 or 201.
func (st *state) execute(op *opDef, caller, id string, p any, day int) (int, []byte) {
	if day < st.high {
		return failure("stale_time", "day is lower than the highest accepted day")
	}
	if op.visible != nil && !op.visible(st, caller, p) {
		return failure("not_found", "no such deployment")
	}
	status, body := op.apply(st, id, p, day)
	if (status == 200 || status == 201) && day > st.high {
		st.high = day
	}
	return status, body
}

// replay re-applies a logged request at boot. Refusals changed nothing and only matter as
// idempotency entries.
func (st *state) replay(rec walRec) {
	if rec.Status == 200 || rec.Status == 201 {
		if op := ops[rec.Op]; op != nil {
			if raw, ok := parseJSON([]byte(rec.Body)); ok {
				if o, ok := asObject(raw); ok {
					if p, day, ok := op.parse(o); ok {
						st.execute(op, rec.Caller, rec.ID, p, day)
					}
				}
			}
		}
	}
	st.idem[idemKey{rec.Caller, rec.Key}] = &idemEntry{path: rec.Path, body: rec.Body, status: rec.Status, resp: []byte(rec.Resp)}
}

// ---- reads ------------------------------------------------------------------------------

func (s *server) read(r *http.Request, f func(*http.Request, string, string) reply, id string) reply {
	s.mu.RLock()
	st := s.cur
	caller, ok := st.authenticate(r)
	if !ok {
		s.mu.RUnlock()
		return fail("unauthenticated", "missing or unknown token")
	}
	rep := f(r, caller, id)
	rep.seq = s.st.position()
	s.mu.RUnlock()
	return rep
}

func ok200(v any) reply { return reply{status: 200, body: marshal(v)} }

func (s *server) getDeployment(r *http.Request, caller, id string) reply {
	st := s.cur
	if k := kindOf(caller); k != "team" && k != "ops" {
		return fail("forbidden", "token is not allowed to make this call")
	}
	team, found := st.w.TeamOf(id)
	if !found || (kindOf(caller) == "team" && "team:"+team != caller) {
		return fail("not_found", "no such deployment")
	}
	asOf, refusal := st.asOfParam(r.URL.Query())
	if refusal != nil {
		return *refusal
	}
	d, err := st.w.GetDeployment(id, st.high, asOf)
	if err != nil {
		return fail(err.Code, err.Msg)
	}
	return ok200(map[string]any{"deployment": toDeployment(d)})
}

// asOfParam reads the optional as_of query parameter: an integer from the history floor to the
// highest accepted day, else 422.
func (st *state) asOfParam(q url.Values) (*int, *reply) {
	if _, has := q["as_of"]; !has {
		return nil, nil
	}
	raw := q.Get("as_of")
	n, err := strconv.Atoi(raw)
	if err != nil || !intPattern.MatchString(raw) || len(raw) > 17 {
		rep := fail("validation_failed", "as_of must be a day")
		return nil, &rep
	}
	if e := st.w.CheckAsOf(st.high, n); e != nil {
		rep := fail(e.Code, e.Msg)
		return nil, &rep
	}
	return &n, nil
}

func (s *server) getAdvisory(r *http.Request, caller, id string) reply {
	if kindOf(caller) != "ops" {
		return fail("forbidden", "token is not allowed to make this call")
	}
	a, err := s.cur.w.GetAdvisory(id)
	if err != nil {
		return fail(err.Code, err.Msg)
	}
	return ok200(map[string]any{"advisory": toAdvisory(a)})
}

func (s *server) getSummary(r *http.Request, caller, _ string) reply {
	if kindOf(caller) != "ops" {
		return fail("forbidden", "token is not allowed to make this call")
	}
	st := s.cur
	asOf, refusal := st.asOfParam(r.URL.Query())
	if refusal != nil {
		return *refusal
	}
	sum, err := st.w.Summary(st.high, asOf)
	if err != nil {
		return fail(err.Code, err.Msg)
	}
	day := st.high
	if asOf != nil {
		day = *asOf
	}
	return ok200(map[string]any{"day": day, "open_exposures": sum.OpenExposures,
		"overdue": sum.Overdue, "exploited_open": sum.ExploitedOpen, "risk": sum.Risk})
}

func (s *server) getExposures(r *http.Request, caller, _ string) reply {
	st := s.cur
	k := kindOf(caller)
	if k != "team" && k != "ops" {
		return fail("forbidden", "token is not allowed to make this call")
	}
	q := r.URL.Query()
	depFilter := ""
	if _, has := q["deployment_id"]; has {
		depFilter = q.Get("deployment_id")
		team, found := st.w.TeamOf(depFilter)
		if !found || (k == "team" && "team:"+team != caller) {
			return fail("not_found", "no such deployment")
		}
	}
	eco := ""
	if _, has := q["ecosystem"]; has {
		eco = q.Get("ecosystem")
		if !ecosystems[eco] {
			return fail("validation_failed", "ecosystem must be plain, wren, heron or crane")
		}
	}
	limit := 100
	if _, has := q["limit"]; has {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n < 1 || n > 500 || !intPattern.MatchString(q.Get("limit")) {
			return fail("validation_failed", "limit must be an integer from 1 to 500")
		}
		limit = n
	}
	var after *[2]string
	if _, has := q["after"]; has {
		parts := strings.Split(q.Get("after"), "/")
		if len(parts) != 2 || !idPattern.MatchString(parts[0]) || !idPattern.MatchString(parts[1]) {
			return fail("validation_failed", "after must be <deployment_id>/<advisory_id>")
		}
		after = &[2]string{parts[0], parts[1]}
	}

	asOf, refusal := st.asOfParam(q)
	if refusal != nil {
		return *refusal
	}
	team := ""
	if k == "team" {
		team = strings.TrimPrefix(caller, "team:")
	}
	list, more, err := st.w.ExposuresFor(st.high, asOf, team, depFilter, eco, after, limit)
	if err != nil {
		return fail(err.Code, err.Msg)
	}
	out := make([]exposureW, 0, len(list))
	for _, e := range list {
		out = append(out, toExposure(e))
	}
	return ok200(map[string]any{"exposures": out, "has_more": more})
}

// ---- test endpoints -----------------------------------------------------------------------

func (s *server) testReset(r *http.Request) reply {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		return fail("validation_failed", "invalid request body")
	}
	raw, ok := parseJSON(body)
	if !ok {
		return fail("validation_failed", "invalid request body")
	}
	doc, ok := parseReset(raw)
	if !ok {
		return fail("validation_failed", "invalid reset body")
	}
	st, err := stateFromReset(raw, doc)
	if err != nil {
		return fail("validation_failed", "invalid reset body")
	}
	return s.install(st)
}

func (s *server) testImport(r *http.Request) reply {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<30))
	if err != nil {
		return fail("validation_failed", "invalid request body")
	}
	st, err := loadState(body)
	if err != nil {
		return fail("validation_failed", "not a state document of this service")
	}
	return s.install(st)
}

// install makes st the live state, durably: snapshot first, then the swap.
func (s *server) install(st *state) reply {
	snap, err := st.marshal()
	if err != nil {
		return fail("internal_error", "cannot snapshot state")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.st.rotate(snap); err != nil {
		return fail("internal_error", "storage failure")
	}
	s.cur = st
	return reply{status: http.StatusNoContent}
}

func (s *server) testExport() reply {
	s.mu.RLock()
	b, err := s.cur.marshal()
	seq := s.st.position()
	s.mu.RUnlock()
	if err != nil {
		return fail("internal_error", "cannot export state")
	}
	return reply{status: 200, body: b, seq: seq}
}

var _ = engine.New
