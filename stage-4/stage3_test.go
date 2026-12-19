package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestRequiresValidationAndRecord(t *testing.T) {
	r := boot(t, t.TempDir())
	defer r.srv.Close()
	r.want(204, "", "POST", "/_test/reset", "", "", resetBody)

	rel := func(body string) string {
		return `{"ecosystem":"wren","package":"app","version":"1.0.0","day":1,` + body + `}`
	}
	bad := []string{
		`"requires":null`,
		`"requires":{}`,
		`"requires":[{"package":"libz"}]`,
		`"requires":[{"package":"libz","range":{"introduced":"1.0.0"}}]`,
		`"requires":[{"package":"libz","range":{"introduced":"1.0.0","fixed":"2.0.0"},"extra":1}]`,
		`"requires":[{"package":"libz","range":{"introduced":"1.0.0","fixed":"2.0.0","x":1}}]`,
		`"requires":[{"package":"libz","ecosystem":"wren","range":{"introduced":null,"fixed":null}}]`,
		`"requires":[{"package":"app","range":{"introduced":null,"fixed":null}}]`,
		`"requires":[{"package":"libz","range":{"introduced":null,"fixed":null}},{"package":"libz","range":{"introduced":null,"fixed":null}}]`,
		`"requires":[{"package":"Libz","range":{"introduced":null,"fixed":null}}]`,
		`"requires":[{"package":"libz","range":{"introduced":"2.0.0","fixed":"1.0.0"}}]`,
		`"requires":[{"package":"libz","range":{"introduced":"1.0.0","fixed":"1.0.0"}}]`,
		`"requires":[{"package":"libz","range":{"introduced":"1.0","fixed":null}}]`,
	}
	for i, b := range bad {
		r.want(422, "validation_failed", "POST", "/releases", "ff", "bad"+string(rune('a'+i)), rel(b))
	}
	var many []string
	for i := 0; i < 11; i++ {
		many = append(many, `{"package":"dep`+string(rune('a'+i))+`","range":{"introduced":null,"fixed":null}}`)
	}
	r.want(422, "validation_failed", "POST", "/releases", "ff", "many", rel(`"requires":[`+strings.Join(many, ",")+`]`))
	r.want(201, `"requires":[]`, "POST", "/releases", "ff", "ok0", `{"ecosystem":"wren","package":"libz","version":"1.0.0","day":1}`)
	r.want(201, `"requires":[]`, "POST", "/releases", "ff", "ok1", `{"ecosystem":"wren","package":"libz","version":"1.4.0","day":1,"requires":[]}`)
	ten := strings.Join(many[:10], ",")
	r.want(201, `"requires":[{"package":"depa","range":{"introduced":null,"fixed":null}}`, "POST", "/releases", "ff", "ok2",
		`{"ecosystem":"wren","package":"app","version":"1.0.0","day":1,"requires":[`+ten+`]}`)
	r.want(201, `"requires":[{"package":"libz","range":{"introduced":"1.0.0","fixed":"2.0.0"}}]`, "POST", "/releases", "ff", "ok3",
		`{"ecosystem":"wren","package":"api","version":"1.0.0","day":1,"requires":[{"package":"libz","range":{"introduced":"1.0.0","fixed":"2.0.0"}}]}`)
	// the yank answer is the release as released, not its requirements
	r.want(200, `"yank":{"ecosystem":"wren","package":"api","version":"1.0.0","day":2}`, "POST", "/yanks", "ff", "yk",
		`{"ecosystem":"wren","package":"api","version":"1.0.0","day":2}`)

	// via: api requires libz, so libz is reached from api; app and api are top-level
	r.want(200, "", "POST", "/deployments/d1/scans", "ss", "sc", `{"day":3,"packages":[
		{"ecosystem":"wren","package":"api","version":"1.0.0"},{"ecosystem":"wren","package":"libz","version":"1.0.0"}]}`)
	r.want(201, "", "POST", "/advisories", "ff", "ad",
		`{"advisory_id":"A1","ecosystem":"wren","package":"libz","ranges":[{"introduced":null,"fixed":"1.4.0"}],"severity":50,"likelihood":5,"day":4}`)
	r.want(201, "", "POST", "/advisories", "ff", "ad2",
		`{"advisory_id":"A2","ecosystem":"wren","package":"api","ranges":[{"introduced":null,"fixed":"2.0.0"}],"severity":50,"likelihood":5,"day":4}`)
	body := r.want(200, `"via":["api"]`, "GET", "/exposures", "oo", "", "")
	if !strings.Contains(body, `"advisory_id":"A2"`) || strings.Count(body, `"via":["api"]`) != 2 {
		t.Fatalf("api is top-level and reaches itself and libz: %s", body)
	}
}

func TestAsOf(t *testing.T) {
	r := boot(t, t.TempDir())
	defer r.srv.Close()
	r.want(204, "", "POST", "/_test/reset", "", "", resetBody)
	r.want(201, "", "POST", "/releases", "ff", "1", `{"package":"libz","version":"1.0.0","day":1}`)
	r.want(201, "", "POST", "/releases", "ff", "2", `{"package":"libz","version":"1.3.0","day":1}`)
	r.want(200, "", "POST", "/deployments/d1/scans", "ss", "3", `{"day":2,"packages":[{"package":"libz","version":"1.0.0"}]}`)
	r.want(201, "", "POST", "/advisories", "ff", "4",
		`{"advisory_id":"A1","package":"libz","ranges":[{"introduced":"1.0.0","fixed":"1.3.0"}],"severity":95,"likelihood":5,"day":3}`)
	r.want(200, "", "POST", "/advisories/A1/exploited", "ff", "5", `{"day":6}`)
	r.want(200, "", "POST", "/deployments/d1/scans", "ss", "6", `{"day":9,"packages":[{"package":"libz","version":"1.3.0"}]}`)
	r.want(200, "", "POST", "/deployments/d1/changes", "oo", "7", `{"day":10,"criticality":5}`)

	// before the advisory: nothing; at day 3: open and not exploited; at day 6 exploited; at day 9 closed
	r.want(200, `"exposures":[]`, "GET", "/exposures?as_of=2", "oo", "", "")
	r.want(200, `"advisory_id":"A1"`, "GET", "/exposures?as_of=3", "oo", "", "")
	r.want(200, `"exploited":false`, "GET", "/exposures?as_of=5", "oo", "", "")
	r.want(200, `"exploited":true`, "GET", "/exposures?as_of=6", "oo", "", "")
	r.want(200, `"fix_by":10`, "GET", "/exposures?as_of=8&deployment_id=d1", "oo", "", "")
	r.want(200, `"exposures":[]`, "GET", "/exposures?as_of=9", "oo", "", "")
	r.want(200, `"open_exposures":1`, "GET", "/summary?as_of=4", "oo", "", "")
	r.want(200, `"day":4`, "GET", "/summary?as_of=4", "oo", "", "")
	r.want(200, `"risk":2850`, "GET", "/summary?as_of=6", "oo", "", "")
	r.want(200, `"day":10`, "GET", "/summary", "oo", "", "")
	// deployments as they stood
	r.want(200, `"criticality":3,"windows":[0,3],"packages":[{"ecosystem":"plain","package":"libz","version":"1.0.0"}],"last_scan_day":2`, "GET", "/deployments/d1?as_of=5", "tt1", "", "")
	r.want(200, `"packages":[],"last_scan_day":null`, "GET", "/deployments/d1?as_of=1", "oo", "", "")
	r.want(200, `"criticality":3`, "GET", "/deployments/d1?as_of=9", "oo", "", "")
	r.want(200, `"criticality":5`, "GET", "/deployments/d1?as_of=10", "oo", "", "")

	// the range of as_of, and the order of the checks
	for _, bad := range []string{"-1", "11", "x", "", "1.0", "1e1", "+1", "007x"} {
		r.want(422, "validation_failed", "GET", "/exposures?as_of="+bad, "oo", "", "")
		r.want(422, "validation_failed", "GET", "/summary?as_of="+bad, "oo", "", "")
		r.want(422, "validation_failed", "GET", "/deployments/d1?as_of="+bad, "oo", "", "")
	}
	r.want(200, "", "GET", "/exposures?as_of=0", "oo", "", "")
	r.want(200, "", "GET", "/exposures?as_of=10", "oo", "", "")
	r.want(422, "validation_failed", "GET", "/exposures?limit=0&as_of=3", "oo", "", "")
	r.want(422, "validation_failed", "GET", "/exposures?limit=5&after=a&as_of=3", "oo", "", "")
	r.want(404, "not_found", "GET", "/exposures?deployment_id=zz&as_of=99", "oo", "", "")
	r.want(404, "not_found", "GET", "/deployments/zz?as_of=99", "oo", "", "")
	r.want(404, "not_found", "GET", "/deployments/d2?as_of=99", "tt1", "", "")
	r.want(403, "forbidden", "GET", "/summary?as_of=99", "tt1", "", "")
	r.want(401, "unauthenticated", "GET", "/summary?as_of=99", "", "", "")
}

// A document exported by an earlier stage is accepted, answers completed before the export are
// repeated exactly, and the past can be read from the document's highest day on.
func TestImportEarlierStages(t *testing.T) {
	for _, stage := range []struct {
		name  string
		floor int
	}{{"stage1", 7}, {"stage2", 7}} {
		stage := stage
		t.Run(stage.name, func(t *testing.T) {
			export, err := os.ReadFile("testdata/" + stage.name + "_export.json")
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile("testdata/" + stage.name + "_calls.json")
			if err != nil {
				t.Fatal(err)
			}
			var calls []struct {
				Path, Token, Key string
				Body             json.RawMessage
				Status           int
				Response         string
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
				r.want(200, `"day":7`, "GET", "/summary", "oo", "", "")
				r.want(422, "validation_failed", "GET", "/summary?as_of=6", "oo", "", "")
				r.want(422, "validation_failed", "GET", "/exposures?as_of=0", "oo", "", "")
				r.want(422, "validation_failed", "GET", "/deployments/d1?as_of=6", "oo", "", "")
				r.want(200, `"day":7`, "GET", "/summary?as_of=7", "oo", "", "")
				r.want(200, `"exposures"`, "GET", "/exposures?as_of=7", "oo", "", "")
				r.want(200, `"deployment_id":"d1"`, "GET", "/deployments/d1?as_of=7", "oo", "", "")
				r.want(409, "already_planned", "POST", "/plans", "oo", "p9", `{"day":7,"slots":3}`)
			}
			check(r)
			r.srv.Close()
			// the floor survives a restart of the service that took the state over
			r = boot(t, dir)
			defer r.srv.Close()
			check(r)
			// and the quarter goes on, with history from here
			r.want(201, `"requires":[]`, "POST", "/releases", "ff2", "z2", `{"package":"libz","version":"1.9.0","day":8}`)
			r.want(200, `"day":8`, "GET", "/summary?as_of=8", "oo", "", "")
			r.want(200, `"day":7`, "GET", "/summary?as_of=7", "oo", "", "")
			r.want(422, "validation_failed", "GET", "/summary?as_of=6", "oo", "", "")
			r.want(201, `"plan"`, "POST", "/plans", "oo", "p10", `{"day":8,"slots":3}`)
		})
	}
}
