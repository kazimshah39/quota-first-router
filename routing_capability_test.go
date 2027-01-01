package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

func TestObservationCapability(t *testing.T) {
	for _, code := range []int{404, 405, 401, 403, 500, 503} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != codexRoutingPath {
					w.Write([]byte(`{}`))
					return
				}
				if calls.Add(1) == 1 {
					w.WriteHeader(code)
					return
				}
				w.Write([]byte(`{"status":""}`))
			}))
			defer s.Close()
			connection := func() *warmupCPA { return &warmupCPA{client: s.Client(), endpoint: s.URL} }
			e := &engine{resetCPA: connection()}
			q := routingObservation{Member: "fixture", Digest: "test"}
			var wg sync.WaitGroup
			for range 16 {
				wg.Add(1)
				go func() { defer wg.Done(); e.sendRoutingObservation(context.Background(), q) }()
			}
			wg.Wait()
			expected := int32(16)
			if code == 404 || code == 405 {
				expected = 1
			}
			if calls.Load() != expected {
				t.Fatalf("got %d observation calls, want %d", calls.Load(), expected)
			}
			if err := e.resetCPA.get(context.Background(), warmupAuthFiles, &struct{}{}); err != nil {
				t.Fatal(err)
			}
			e.resetCPA = connection()
			if _, ok := e.sendRoutingObservation(context.Background(), q); !ok {
				t.Fatal("new connection must probe again")
			}
		})
	}
}

func TestObservationRouteRemoved(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Write([]byte(`{"status":"cooldown"}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer s.Close()
	e := &engine{resetCPA: &warmupCPA{client: s.Client(), endpoint: s.URL}}
	for i := range 3 {
		_, ok := e.sendRoutingObservation(context.Background(), routingObservation{Member: "x", Digest: "y"})
		if ok != (i == 0) {
			t.Fatal("unexpected routing response", i)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("missing route kept being called")
	}
}
