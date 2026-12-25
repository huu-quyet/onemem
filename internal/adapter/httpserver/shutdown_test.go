package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// A write that waits for the database when the process is told to stop still
// lands, and its client gets the receipt.
func TestShutdownLetsAWriteFinish(t *testing.T) {
	var srv *Server
	_, dsn := newTestServerAt(t, cache.NewNop(), 0, func(s *Server) { srv = s })
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.cfg.ListenAddr = l.Addr().String()
	l.Close()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	served := make(chan error, 1)
	go func() { served <- srv.ListenAndServe(ctx) }()
	base := "http://" + srv.cfg.ListenAddr
	waitFor(t, func() bool {
		res, err := http.Get(base + "/healthz")
		if err != nil {
			return false
		}
		res.Body.Close()
		return true
	})

	db := testpg.SQL(t, dsn)
	lock, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback() }()
	if _, err := lock.Exec("LOCK TABLE onemem.events IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"events": []json.RawMessage{claudeFixtures(t)[0].raw}})
	status := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest("POST", base+"/v1/events", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-OneMem-Replay", "true")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			status <- 0
			return
		}
		res.Body.Close()
		status <- res.StatusCode
	}()
	waitFor(t, func() bool {
		var waiting int
		err := db.QueryRow("SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'").Scan(&waiting)
		return err == nil && waiting > 0
	})
	stop()
	time.Sleep(200 * time.Millisecond) // time for a wrong server to cancel the write
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := <-status; got != http.StatusOK {
		t.Errorf("the write in flight answered %d", got)
	}
	if err := <-served; err != nil {
		t.Errorf("serve: %v", err)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached in 10 s")
		}
	}
}
