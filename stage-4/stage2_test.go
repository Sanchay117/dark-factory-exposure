package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestEcosystemsYanksAndFreezes(t *testing.T) {
	r := boot(t, t.TempDir())
	defer r.srv.Close()
	r.want(204, "", "POST", "/_test/reset", "", "", resetBody)

	r.want(422, "validation_failed", "POST", "/releases", "ff", "e1", `{"ecosystem":"npm","package":"libz","version":"1.0.0","day":1}`)
	r.want(422, "validation_failed", "POST", "/releases", "ff", "e2", `{"ecosystem":null,"package":"libz","version":"1.0.0","day":1}`)
	r.want(422, "validation_failed", "POST", "/releases", "ff", "e3", `{"ecosystem":"heron","package":"libz","version":"1.0.0.0.0.0","day":1}`)
	r.want(422, "validation_failed", "POST", "/releases", "ff", "e4", `{"ecosystem":"plain","package":"libz","version":"1.0","day":1}`)
	r.want(422, "validation_failed", "POST", "/releases", "ff", "e5", `{"ecosystem":"wren","package":"libz","version":"1.0.0-`+strings.Repeat("a", 64)+`","day":1}`)
	r.want(201, `"ecosystem":"heron"`, "POST", "/releases", "ff", "e6", `{"ecosystem":"heron","package":"libz","version":"2.0","day":1}`)
	r.want(201, `"ecosystem":"plain"`, "POST", "/releases", "ff", "e7", `{"package":"libz","version":"2.0.0","day":1}`)
	// the same version written another way is already released
	r.want(409, "already_released", "POST", "/releases", "ff", "e8", `{"ecosystem":"heron","package":"libz","version":"2.0.0","day":1}`)
	r.want(409, "already_released", "POST", "/releases", "ff", "e9", `{"ecosystem":"heron","package":"libz","version":"0!2","day":1}`)

	// yanks name the release as released, on the day of the yank
	r.want(409, "unknown_release", "POST", "/yanks", "ff", "y1", `{"ecosystem":"wren","package":"libz","version":"2.0.0","day":2}`)
	r.want(403, "forbidden", "POST", "/yanks", "ss", "y2", `{"ecosystem":"heron","package":"libz","version":"2.0","day":2}`)
	r.want(200, `"yank":{"ecosystem":"heron","package":"libz","version":"2.0","day":2}`, "POST", "/yanks", "ff", "y3", `{"ecosystem":"heron","package":"libz","version":"2.0.0","day":2}`)
	r.want(409, "already_yanked", "POST", "/yanks", "ff", "y4", `{"ecosystem":"heron","package":"libz","version":"2.0","day":2}`)
	r.want(200, `"yank"`, "POST", "/yanks", "ff", "y3", `{"ecosystem":"heron","package":"libz","version":"2.0.0","day":2}`)

	// freezes: team own, ops any, foreign is 404
	fr := `{"deployment_id":"d1","from":12,"until":15,"day":10}`
	r.want(201, `"freeze":{"deployment_id":"d1","from":12,"until":15,"day":10}`, "POST", "/freezes", "tt1", "f1", fr)
	r.want(201, `"freeze"`, "POST", "/freezes", "tt1", "f1", fr)
	r.want(404, "not_found", "POST", "/freezes", "tt2", "f2", fr)
	r.want(404, "not_found", "POST", "/freezes", "oo", "f3", `{"deployment_id":"zz","from":12,"until":15,"day":10}`)
	r.want(403, "forbidden", "POST", "/freezes", "ff", "f4", fr)
	r.want(422, "validation_failed", "POST", "/freezes", "oo", "f5", `{"deployment_id":"d1","from":9,"until":15,"day":10}`)
	r.want(422, "validation_failed", "POST", "/freezes", "oo", "f6", `{"deployment_id":"d1","from":12,"until":11,"day":10}`)
	r.want(201, `"freeze"`, "POST", "/freezes", "oo", "f7", `{"deployment_id":"d2","from":10,"until":10,"day":10}`)
	r.want(409, "stale_time", "POST", "/freezes", "oo", "f8", `{"deployment_id":"d2","from":10,"until":10,"day":9}`)
	// order: body shape (422), key repeat, stale_time (409), and only then 404 for the deployment
	r.want(422, "validation_failed", "POST", "/freezes", "oo", "g1", `{"deployment_id":"zz","from":15,"until":14,"day":10}`)
	r.want(422, "validation_failed", "POST", "/freezes", "oo", "g2", `{"deployment_id":7,"from":15,"until":16,"day":10}`)
	r.want(422, "validation_failed", "POST", "/freezes", "tt2", "g3", `{"deployment_id":"d1","from":9,"until":16,"day":10}`)
	r.want(409, "stale_time", "POST", "/freezes", "oo", "g4", `{"deployment_id":"zz","from":15,"until":16,"day":9}`)
	r.want(409, "stale_time", "POST", "/freezes", "tt2", "g5", `{"deployment_id":"d1","from":15,"until":16,"day":9}`)
	first := r.want(404, "not_found", "POST", "/freezes", "oo", "g6", `{"deployment_id":"zz","from":15,"until":16,"day":10}`)
	if again := r.want(404, "not_found", "POST", "/freezes", "oo", "g6", `{"deployment_id":"zz","from":15,"until":16,"day":10}`); again != first {
		t.Fatalf("refusal not replayed: %s vs %s", again, first)
	}
	r.want(409, "idempotency_key_reuse", "POST", "/freezes", "oo", "g6", `{"deployment_id":"d1","from":15,"until":16,"day":10}`)
	// a refusal of the yank is a state refusal too: stale_time comes first
	r.want(409, "stale_time", "POST", "/yanks", "ff", "g7", `{"ecosystem":"wren","package":"libz","version":"9.9.9","day":3}`)
	r.want(409, "unknown_release", "POST", "/yanks", "ff", "g8", `{"ecosystem":"wren","package":"libz","version":"9.9.9","day":10}`)
	r.want(422, "validation_failed", "POST", "/yanks", "ff", "g9", `{"ecosystem":"wren","package":"libz","version":"9.9","day":10}`)

	r.want(422, "validation_failed", "GET", "/exposures?ecosystem=npm", "oo", "", "")
	r.want(422, "validation_failed", "GET", "/exposures?ecosystem=", "oo", "", "")
	r.want(200, `"exposures":[]`, "GET", "/exposures?ecosystem=wren", "oo", "", "")
}

func TestDashboardIsServedWithoutToken(t *testing.T) {
	r := boot(t, t.TempDir())
	defer r.srv.Close()
	page := r.want(200, "dashboard-token", "GET", "/dashboard", "", "", "")
	for _, id := range []string{"dashboard-open", "dashboard-refresh", "dashboard-error", "summary-day",
		"summary-open-exposures", "summary-overdue", "summary-exploited-open", "summary-risk",
		"exposures-ecosystem", `data-testid="exposures"`} {
		if !strings.Contains(page, id) {
			t.Errorf("dashboard lacks %s", id)
		}
	}
	for _, bad := range []string{"http://", "https://", "//cdn", "@import"} {
		if strings.Contains(page, bad) {
			t.Errorf("dashboard mentions %q", bad)
		}
	}
}

// A document exported by the stage-1 service is accepted, and answers completed before the
// export are repeated exactly as they were sent.
func TestImportStage1Export(t *testing.T) {
	export, err := os.ReadFile("testdata/stage1_export.json")
	if err != nil {
		t.Fatal(err)
	}
	var calls []struct {
		Path, Token, Key string
		Body             json.RawMessage
		Status           int
		Response         string
	}
	raw, err := os.ReadFile("testdata/stage1_calls.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &calls); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	r := boot(t, dir)
	r.want(204, "", "POST", "/_test/reset", "", "", resetBody)
	r.want(204, "", "POST", "/_test/import", "", "", string(export))
	check := func(r *rig) {
		for _, c := range calls {
			token := c.Token
			if token == "ff" {
				token = "ff2" // the feed's token changed in the exported quarter
			}
			got, body := r.call("POST", c.Path, token, c.Key, string(c.Body))
			if got != c.Status || body != c.Response {
				t.Fatalf("%s %s replayed as %d %s, first %d %s", c.Path, c.Key, got, body, c.Status, c.Response)
			}
		}
		// the plain package, now carrying its ecosystem, as the last scan left it
		r.want(200, `"packages":[{"ecosystem":"plain","package":"libz","version":"1.0.0"}]`, "GET", "/deployments/d1", "oo", "", "")
		r.want(200, `"day":7`, "GET", "/summary", "oo", "", "")
		r.want(409, "already_planned", "POST", "/plans", "oo", "p9", `{"day":7,"slots":3}`)
		r.want(409, "stale_time", "POST", "/plans", "oo", "p8", `{"day":6,"slots":3}`)
		r.want(401, "unauthenticated", "POST", "/releases", "ff", "z1", `{"package":"libz","version":"1.4.0","day":7}`)
	}
	check(r)
	r.srv.Close()
	// and after a restart of the service that took it over
	r = boot(t, dir)
	defer r.srv.Close()
	check(r)
	r.want(201, "", "POST", "/releases", "ff2", "z2", `{"package":"libz","version":"1.4.0","day":8}`)
	r.want(201, `"plan"`, "POST", "/plans", "oo", "p10", `{"day":8,"slots":3}`)
}
