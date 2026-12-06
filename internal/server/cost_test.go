package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	pb "github.com/Abolfazlrwm/rategate/api/proto"
)

func TestServer_CostWithNamedPolicy(t *testing.T) {
	_, rest := newTestServer(t)
	engine := rest.Engine()
	post := func(body string) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodPost, "/v1/check", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		var m map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		return w.Code, m
	}
	// "strict" is limit 2: one request of cost 2 drains it.
	if code, m := post(`{"key":"c","limit_name":"strict","cost":2}`); code != http.StatusOK || m["remaining"] != float64(0) {
		t.Fatalf("cost 2: status=%d body=%v", code, m)
	}
	if code, _ := post(`{"key":"c","limit_name":"strict"}`); code != http.StatusTooManyRequests {
		t.Fatalf("follow-up: status=%d want 429", code)
	}
	// A cost above the policy limit can never be admitted: 400, not 429.
	if code, _ := post(`{"key":"d","limit_name":"strict","cost":3}`); code != http.StatusBadRequest {
		t.Fatalf("cost > limit: status=%d want 400", code)
	}
	if code, _ := post(`{"key":"d","limit_name":"strict","cost":-1}`); code != http.StatusBadRequest {
		t.Fatalf("negative cost: status=%d want 400", code)
	}
}

func TestGRPCServer_Cost(t *testing.T) {
	core, _ := newTestServer(t)
	g := NewGRPCServer(core)
	resp, err := g.CheckRateLimit(context.Background(), &pb.CheckRateLimitRequest{
		Key: "g", Algorithm: "tokenbucket", Limit: 10, RefillPerSecond: 1, Cost: 7,
	})
	if err != nil || !resp.GetAllowed() || resp.GetRemaining() != 3 {
		t.Fatalf("resp=%v err=%v", resp, err)
	}
	_, err = core.Check(context.Background(), CheckRequest{Key: "g", PolicyName: "strict", Cost: 5}, time.Now())
	if !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("cost over named limit: %v", err)
	}
}
