package main

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"time"
)

// compactAfter is the number of replayed log records beyond which boot folds the log into a
// fresh snapshot.
const compactAfter = 2000

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func main() {
	port := env("PORT", "8080")
	dir := env("DATA_DIR", "/data")

	st, snap, recs, err := openStore(dir)
	if err != nil {
		log.Fatalf("open store: %v", err)
	}
	cur := newState()
	if snap != nil {
		if cur, err = loadState(snap); err != nil {
			log.Fatalf("load snapshot: %v", err)
		}
	}
	for _, payload := range recs {
		var rec walRec
		if err := json.Unmarshal(payload, &rec); err != nil {
			log.Printf("skipping unreadable log record: %v", err)
			continue
		}
		cur.replay(rec)
	}
	if len(recs) > compactAfter {
		if b, err := cur.marshal(); err == nil {
			if err := st.rotate(b); err != nil {
				log.Printf("compaction skipped: %v", err)
			}
		}
	}
	st.start()

	srv := &server{st: st, cur: cur}
	ln, err := net.Listen("tcp", net.JoinHostPort("0.0.0.0", port))
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	hs := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second}
	log.Printf("exposure listening on %s, data in %s", ln.Addr(), dir)
	log.Fatal(hs.Serve(ln))
}
