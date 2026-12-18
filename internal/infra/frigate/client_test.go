package frigate

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestListEvents_DecodesFlexiblePayload(t *testing.T) {
	var gotQuery map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		fmt.Fprint(w, `[
		  {"id":"1","camera":"front","label":"person","sub_label":null,"start_time":1700000000.5,"end_time":1700000010.25,
		   "has_clip":true,"has_snapshot":true,"data":{"score":0.87}},
		  {"id":"2","camera":"back","label":"car","sub_label":["bob",0.9],"start_time":1700000020,"end_time":null,
		   "has_clip":false,"has_snapshot":true,"data":null},
		  {"id":3}
		]`)
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/", srv.Client(), testLogger())
	events, err := c.ListEvents(context.Background(), time.Unix(1, 0), time.Unix(2, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2 (malformed one skipped)", len(events))
	}
	if events[0].Score == nil || *events[0].Score != 0.87 || events[0].SubLabel != "" || events[0].EndTime.IsZero() {
		t.Fatalf("event 0 decoded wrong: %+v", events[0])
	}
	if events[1].SubLabel != "bob" || !events[1].EndTime.IsZero() {
		t.Fatalf("event 1 decoded wrong: %+v", events[1])
	}
	if gotQuery["sort"][0] != "date_asc" || gotQuery["in_progress"][0] != "0" {
		t.Fatalf("unexpected query: %v", gotQuery)
	}
}

func TestListEvents_Paginates(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Query().Get("offset") == "0" {
			fmt.Fprint(w, `[{"id":"1"},{"id":"2"}]`)
			return
		}
		fmt.Fprint(w, `[{"id":"3"}]`)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, srv.Client(), testLogger())
	c.pageSize = 2
	events, err := c.ListEvents(context.Background(), time.Unix(1, 0), time.Unix(2, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || calls != 2 {
		t.Fatalf("events=%d calls=%d, want 3 and 2", len(events), calls)
	}
}

func TestListEvents_Errors(t *testing.T) {
	for name, handler := range map[string]http.HandlerFunc{
		"http 500":   func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "nope", 500) },
		"not a list": func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"error":"x"}`) },
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(handler)
			defer srv.Close()
			c := NewClient(srv.URL, srv.Client(), testLogger())
			if _, err := c.ListEvents(context.Background(), time.Unix(1, 0), time.Unix(2, 0)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}
