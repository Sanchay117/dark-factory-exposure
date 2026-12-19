package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"exposure/engine"
)

const (
	stateFormat = "exposure-state"
	// stateVersion is the version this service writes. Documents of versions 1 (stage 1) and 2
	// (stage 2) are still accepted: they carry no history, so reads of the past start at their
	// highest day.
	stateVersion    = 3
	minStateVersion = 1
)

// state is everything the service knows: the engine's domain state plus the access table, the
// highest accepted day and the completed idempotent responses. Guarded by server.mu.
type state struct {
	w       *engine.World
	reset   json.RawMessage // the reset body this state grew from (null before the first reset)
	teams   map[string]bool
	tokenOf map[string]string // caller -> its current token
	byToken map[string]string // current token -> caller
	held    map[string]bool   // every token any caller has held
	high    int               // highest accepted day
	idem    map[idemKey]*idemEntry
}

type idemKey struct{ caller, key string }

type idemEntry struct {
	path   string
	body   string // canonical request body
	status int
	resp   []byte
}

func newState() *state {
	return &state{
		w:       engine.New(),
		reset:   json.RawMessage("null"),
		teams:   map[string]bool{},
		tokenOf: map[string]string{},
		byToken: map[string]string{},
		held:    map[string]bool{},
		idem:    map[idemKey]*idemEntry{},
	}
}

// ---- reset ------------------------------------------------------------------------------

type teamInit struct{ id, token string }

type resetDoc struct {
	teams       []teamInit
	deployments []engine.DeploymentInit
	feed        string
	scanner     string
	ops         string
}

// parseReset checks a reset body in full: types, unknown fields, uniqueness, references.
func parseReset(raw json.RawMessage) (*resetDoc, bool) {
	o, ok := asObject(raw)
	if !ok || !o.onlyKeys([]string{"teams", "deployments", "feed_token", "scanner_token", "ops_token"}) {
		return nil, false
	}
	doc := &resetDoc{}
	tokens := map[string]bool{}
	token := func(key string) (string, bool) {
		s, ok := o.str(key)
		if !ok || s == "" || tokens[s] {
			return "", false
		}
		tokens[s] = true
		return s, true
	}
	var ok1, ok2, ok3 bool
	doc.feed, ok1 = token("feed_token")
	doc.scanner, ok2 = token("scanner_token")
	doc.ops, ok3 = token("ops_token")
	if !ok1 || !ok2 || !ok3 {
		return nil, false
	}
	teams, ok := asArray(o["teams"])
	if !ok {
		return nil, false
	}
	known := map[string]bool{}
	for _, raw := range teams {
		t, ok := asObject(raw)
		if !ok || !t.onlyKeys([]string{"team_id", "token"}) {
			return nil, false
		}
		id, ok1 := t.id("team_id")
		tok, ok2 := t.str("token")
		if !ok1 || !ok2 || tok == "" || known[id] || tokens[tok] {
			return nil, false
		}
		known[id], tokens[tok] = true, true
		doc.teams = append(doc.teams, teamInit{id, tok})
	}
	deps, ok := asArray(o["deployments"])
	if !ok {
		return nil, false
	}
	seen := map[string]bool{}
	for _, raw := range deps {
		d, ok := asObject(raw)
		if !ok || !d.onlyKeys([]string{"deployment_id", "team_id", "criticality", "windows"}) {
			return nil, false
		}
		id, ok1 := d.id("deployment_id")
		team, ok2 := d.id("team_id")
		crit, ok3 := d.intIn("criticality", 1, 5)
		windows, ok4 := parseWindows(d["windows"])
		if !ok1 || !ok2 || !ok3 || !ok4 || seen[id] || !known[team] {
			return nil, false
		}
		seen[id] = true
		doc.deployments = append(doc.deployments, engine.DeploymentInit{
			DeploymentID: id, TeamID: team, Criticality: crit, Windows: windows})
	}
	return doc, true
}

// stateFromReset builds a fresh state from a validated reset body.
func stateFromReset(raw json.RawMessage, doc *resetDoc) (*state, error) {
	st := newState()
	if err := st.w.Reset(doc.deployments); err != nil {
		return nil, errors.New(err.Msg)
	}
	st.reset = append(json.RawMessage(nil), raw...)
	give := func(caller, token string) {
		st.tokenOf[caller] = token
		st.byToken[token] = caller
		st.held[token] = true
	}
	give("feed", doc.feed)
	give("scanner", doc.scanner)
	give("ops", doc.ops)
	for _, t := range doc.teams {
		st.teams[t.id] = true
		give("team:"+t.id, t.token)
	}
	return st, nil
}

// ---- export, import and snapshots -------------------------------------------------------

type stateDoc struct {
	Format  string            `json:"format"`
	Version int               `json:"version"`
	Reset   json.RawMessage   `json:"reset"`
	Tokens  map[string]string `json:"tokens"`
	Held    []string          `json:"held_tokens"`
	Day     *int              `json:"day"`
	Idem    []idemDoc         `json:"idempotency"`
	Engine  json.RawMessage   `json:"engine"`
}

type idemDoc struct {
	Caller   string          `json:"caller"`
	Key      string          `json:"key"`
	Path     string          `json:"path"`
	Body     string          `json:"body"`
	Status   int             `json:"status"`
	Response json.RawMessage `json:"response"`
}

func (st *state) marshal() ([]byte, error) {
	eng, err := st.w.Export()
	if err != nil {
		return nil, err
	}
	doc := stateDoc{Format: stateFormat, Version: stateVersion, Reset: st.reset,
		Tokens: st.tokenOf, Day: &st.high, Engine: eng}
	doc.Held = make([]string, 0, len(st.held))
	for t := range st.held {
		doc.Held = append(doc.Held, t)
	}
	sort.Strings(doc.Held)
	doc.Idem = make([]idemDoc, 0, len(st.idem))
	for k, e := range st.idem {
		doc.Idem = append(doc.Idem, idemDoc{k.caller, k.key, e.path, e.body, e.status, e.resp})
	}
	sort.Slice(doc.Idem, func(i, j int) bool {
		if doc.Idem[i].Caller != doc.Idem[j].Caller {
			return doc.Idem[i].Caller < doc.Idem[j].Caller
		}
		return doc.Idem[i].Key < doc.Idem[j].Key
	})
	return marshal(doc), nil
}

var errBadState = errors.New("not a state document of this service")

// loadState rebuilds a state from a document marshal produced, checking everything; the engine
// state goes into a fresh World so that a failure leaves nothing behind.
func loadState(b []byte) (*state, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var doc stateDoc
	if err := dec.Decode(&doc); err != nil {
		return nil, errBadState
	}
	if _, err := dec.Token(); err == nil {
		return nil, errBadState
	}
	if doc.Format != stateFormat || doc.Version < minStateVersion || doc.Version > stateVersion || doc.Day == nil || *doc.Day < 0 || *doc.Day > maxDay ||
		len(doc.Engine) == 0 || doc.Tokens == nil || doc.Held == nil || doc.Idem == nil {
		return nil, errBadState
	}
	st := newState()
	if !isNull(doc.Reset) {
		rd, ok := parseReset(doc.Reset)
		if !ok {
			return nil, errBadState
		}
		fresh, err := stateFromReset(doc.Reset, rd)
		if err != nil {
			return nil, errBadState
		}
		st = fresh
	}
	if err := st.w.Import(doc.Engine); err != nil {
		return nil, errBadState
	}
	if doc.Version < stateVersion {
		st.w.SetHistoryFloor(*doc.Day)
	}
	// the engine's deployments must be the reset's
	if !isNull(doc.Reset) {
		rd, _ := parseReset(doc.Reset)
		for _, d := range rd.deployments {
			if team, ok := st.w.TeamOf(d.DeploymentID); !ok || team != d.TeamID {
				return nil, errBadState
			}
		}
	}
	// tokens: exactly the callers the reset defines, each with a distinct held token
	if len(doc.Tokens) != len(st.tokenOf) {
		return nil, errBadState
	}
	held := make(map[string]bool, len(doc.Held))
	for _, t := range doc.Held {
		if t == "" || held[t] {
			return nil, errBadState
		}
		held[t] = true
	}
	for caller := range st.tokenOf {
		if _, ok := doc.Tokens[caller]; !ok {
			return nil, errBadState
		}
	}
	st.tokenOf, st.byToken = map[string]string{}, map[string]string{}
	for caller, tok := range doc.Tokens {
		if tok == "" || !held[tok] || st.byToken[tok] != "" {
			return nil, errBadState
		}
		st.tokenOf[caller] = tok
		st.byToken[tok] = caller
	}
	st.held = held
	st.high = *doc.Day
	for _, e := range doc.Idem {
		if !validCaller(st, e.Caller) || e.Key == "" || len(e.Key) > 200 ||
			e.Status < 200 || e.Status > 599 || !json.Valid(e.Response) || e.Path == "" {
			return nil, errBadState
		}
		k := idemKey{e.Caller, e.Key}
		if _, dup := st.idem[k]; dup {
			return nil, errBadState
		}
		st.idem[k] = &idemEntry{path: e.Path, body: e.Body, status: e.Status, resp: []byte(e.Response)}
	}
	return st, nil
}

func validCaller(st *state, caller string) bool {
	_, ok := st.tokenOf[caller]
	return ok
}

func describe(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprint(err)
}
