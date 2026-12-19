package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const resetBody = `{"teams":[{"team_id":"t1","token":"tt1"},{"team_id":"t2","token":"tt2"}],
"deployments":[{"deployment_id":"d1","team_id":"t1","criticality":3,"windows":[0,3]},
{"deployment_id":"d2","team_id":"t2","criticality":1,"windows":[1]}],
"feed_token":"ff","scanner_token":"ss","ops_token":"oo"}`

type rig struct {
	t   *testing.T
	dir string
	srv *httptest.Server
	st  *store
}

func boot(t *testing.T, dir string) *rig {
	t.Helper()
	st, snap, recs, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cur := newState()
	if snap != nil {
		if cur, err = loadState(snap); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range recs {
		var rec walRec
		if err := json.Unmarshal(p, &rec); err != nil {
			t.Fatal(err)
		}
		cur.replay(rec)
	}
	st.start()
	return &rig{t: t, dir: dir, st: st, srv: httptest.NewServer(newServer(st, cur))}
}

func (r *rig) call(method, path, token, key, body string) (int, string) {
	r.t.Helper()
	req, _ := http.NewRequest(method, r.srv.URL+path, bytes.NewBufferString(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (r *rig) want(status int, contains, method, path, token, key, body string) string {
	r.t.Helper()
	got, resp := r.call(method, path, token, key, body)
	if got != status || !strings.Contains(resp, contains) {
		r.t.Fatalf("%s %s: got %d %s, want %d containing %q", method, path, got, resp, status, contains)
	}
	return resp
}

func TestOrderAndIdempotency(t *testing.T) {
	r := boot(t, t.TempDir())
	defer r.srv.Close()
	r.want(204, "", "POST", "/_test/reset", "", "", resetBody)
	r.want(422, "validation_failed", "POST", "/_test/reset", "", "", `{"teams":[]}`)

	rel := `{"package":"libz","version":"1.0.0","day":2}`
	r.want(401, "unauthenticated", "POST", "/releases", "", "k1", rel)
	r.want(401, "unauthenticated", "POST", "/releases", "nope", "k1", rel)
	r.want(403, "forbidden", "POST", "/releases", "ss", "k1", rel)
	r.want(422, "validation_failed", "POST", "/releases", "ff", "", rel)
	r.want(422, "validation_failed", "POST", "/releases", "ff", "k1", `{"package":"libz","version":"01.0.0","day":2}`)
	r.want(422, "validation_failed", "POST", "/releases", "ff", "k1", `{"package":"libz","version":"1.0.0","day":2,"x":1}`)
	r.want(422, "validation_failed", "POST", "/releases", "ff", "k1", `{"package":"libz","version":"1.0.0","day":2.0}`)
	r.want(422, "validation_failed", "POST", "/releases", "ff", "k1", `{"package":"libz","version":"1.0.0","day":true}`)
	first := r.want(201, `"release"`, "POST", "/releases", "ff", "k1", rel)
	if again := r.want(201, `"release"`, "POST", "/releases", "ff", "k1", ` {"day":2, "version":"1.0.0","package":"libz"} `); again != first {
		t.Fatalf("replay differs: %s vs %s", again, first)
	}
	r.want(409, "idempotency_key_reuse", "POST", "/releases", "ff", "k1", `{"package":"libz","version":"1.0.1","day":2}`)
	r.want(409, "already_released", "POST", "/releases", "ff", "k2", rel)
	// the refusal is replayed too, even after the state would answer otherwise
	r.want(409, "already_released", "POST", "/releases", "ff", "k2", rel)
	// stale time, and a retry of an earlier request is recognised before it
	r.want(201, "", "POST", "/releases", "ff", "k3", `{"package":"libz","version":"1.1.0","day":5}`)
	r.want(409, "stale_time", "POST", "/releases", "ff", "k4", `{"package":"libz","version":"1.2.0","day":4}`)
	r.want(201, `"release"`, "POST", "/releases", "ff", "k1", rel)
	r.want(200, `"open_exposures":0`, "GET", "/summary", "oo", "", "")
	r.want(200, `"day":5`, "GET", "/summary", "oo", "", "")
	r.want(403, "forbidden", "GET", "/summary", "tt1", "", "")
}

func TestTokensAndVisibility(t *testing.T) {
	r := boot(t, t.TempDir())
	defer r.srv.Close()
	r.want(204, "", "POST", "/_test/reset", "", "", resetBody)
	r.want(200, `"deployment_id":"d1"`, "GET", "/deployments/d1", "tt1", "", "")
	r.want(404, "not_found", "GET", "/deployments/d2", "tt1", "", "")
	r.want(404, "not_found", "GET", "/exposures?deployment_id=d2", "tt1", "", "")
	r.want(422, "validation_failed", "GET", "/exposures?limit=0", "oo", "", "")
	r.want(422, "validation_failed", "GET", "/exposures?after=a", "oo", "", "")
	r.want(403, "forbidden", "GET", "/advisories/x", "tt1", "", "")
	r.want(404, "not_found", "GET", "/advisories/x", "oo", "", "")

	r.want(409, "token_taken", "POST", "/tokens", "oo", "a", `{"team_id":"t1","token":"ss","day":1}`)
	r.want(404, "not_found", "POST", "/tokens", "oo", "b", `{"team_id":"zz","token":"new","day":1}`)
	r.want(422, "validation_failed", "POST", "/tokens", "oo", "c", `{"team_id":"t1","role":"feed","token":"new","day":1}`)
	r.want(200, `"team_id":"t1"`, "POST", "/tokens", "oo", "d", `{"team_id":"t1","token":"new1","day":1}`)
	r.want(401, "unauthenticated", "GET", "/deployments/d1", "tt1", "", "")
	r.want(200, "", "GET", "/deployments/d1", "new1", "", "")
	r.want(409, "token_taken", "POST", "/tokens", "oo", "e", `{"team_id":"t2","token":"tt1","day":1}`)
	r.want(200, `"role":"feed"`, "POST", "/tokens", "oo", "f", `{"role":"feed","token":"ff2","day":1}`)
	// keys belong to the caller, not the token
	r.want(201, "", "POST", "/releases", "ff2", "g", `{"package":"libz","version":"1.0.0","day":1}`)
	r.want(201, "", "POST", "/releases", "ff2", "g", `{"package":"libz","version":"1.0.0","day":1}`)
	r.want(409, "idempotency_key_reuse", "POST", "/releases", "ff2", "g", `{"package":"libz","version":"1.0.1","day":1}`)
}

func TestRestartAndTransfer(t *testing.T) {
	dir := t.TempDir()
	r := boot(t, dir)
	r.want(204, "", "POST", "/_test/reset", "", "", resetBody)
	r.want(201, "", "POST", "/releases", "ff", "r1", `{"package":"libz","version":"1.0.0","day":1}`)
	r.want(201, "", "POST", "/releases", "ff", "r2", `{"package":"libz","version":"1.3.0","day":1}`)
	r.want(200, "", "POST", "/deployments/d1/scans", "ss", "s1", `{"day":2,"packages":[{"package":"libz","version":"1.0.0"}]}`)
	r.want(201, "", "POST", "/advisories", "ff", "a1",
		`{"advisory_id":"A1","package":"libz","ranges":[{"introduced":"1.0.0","fixed":"1.3.0"}],"severity":95,"likelihood":5,"day":3}`)
	r.want(200, `"fix_by":10`, "GET", "/exposures", "tt1", "", "")
	r.want(201, `"upgrades":[{"deployment_id":"d1","ecosystem":"plain","package":"libz","version":"1.3.0"}]`, "POST", "/plans", "oo", "p1", `{"day":7,"slots":3}`)
	r.want(409, "already_planned", "POST", "/plans", "oo", "p2", `{"day":7,"slots":3}`)
	exported := r.want(200, `"format"`, "GET", "/_test/export", "", "", "")
	r.srv.Close()

	// kill without shutdown: reopen the same directory
	r = boot(t, dir)
	r.want(200, `"has_more":false`, "GET", "/exposures", "oo", "", "")
	r.want(409, "already_planned", "POST", "/plans", "oo", "p2", `{"day":7,"slots":3}`)
	r.want(201, "upgrades", "POST", "/plans", "oo", "p1", `{"day":7,"slots":3}`)
	r.want(409, "idempotency_key_reuse", "POST", "/plans", "oo", "p1", `{"day":8,"slots":3}`)
	r.want(200, `"day":7`, "GET", "/summary", "oo", "", "")

	r.want(204, "", "POST", "/_test/reset", "", "", resetBody)
	r.want(200, `"day":0`, "GET", "/summary", "oo", "", "")
	r.want(422, "validation_failed", "POST", "/_test/import", "", "", `{"format":"other"}`)
	r.want(422, "validation_failed", "POST", "/_test/import", "", "", `garbage`)
	r.want(200, `"day":0`, "GET", "/summary", "oo", "", "")
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(exported), &doc); err != nil {
		t.Fatal(err)
	}
	for key := range doc {
		cut := map[string]json.RawMessage{}
		for k, v := range doc {
			if k != key {
				cut[k] = v
			}
		}
		b, _ := json.Marshal(cut)
		r.want(422, "validation_failed", "POST", "/_test/import", "", "", string(b))
	}
	r.want(200, `"day":0`, "GET", "/summary", "oo", "", "")
	r.want(204, "", "POST", "/_test/import", "", "", exported)
	r.want(200, `"day":7`, "GET", "/summary", "oo", "", "")
	r.want(409, "already_planned", "POST", "/plans", "oo", "p9", `{"day":7,"slots":3}`)
	r.srv.Close()

	r = boot(t, dir)
	defer r.srv.Close()
	r.want(200, `"day":7`, "GET", "/summary", "oo", "", "")
	r.want(201, "upgrades", "POST", "/plans", "oo", "p1", `{"day":7,"slots":3}`)
}
