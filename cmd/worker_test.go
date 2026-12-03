package cmd

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateWorkerSource(t *testing.T) {
	tests := []struct {
		source  string
		args    []string
		wantErr string
	}{
		{source: "feed"},
		{source: "notifications"},
		{source: "search", args: []string{"xsh"}},
		{source: "user", args: []string{"tech_hashi"}},
		{source: "search", wantErr: "requires a query"},
		{source: "user", wantErr: "requires a handle"},
		{source: "unknown", wantErr: "unknown source"},
	}
	for _, tt := range tests {
		err := validateWorkerSource(tt.source, tt.args)
		if tt.wantErr == "" {
			if err != nil {
				t.Errorf("validateWorkerSource(%q) error = %v", tt.source, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Errorf("validateWorkerSource(%q) error = %v, want %q", tt.source, err, tt.wantErr)
		}
	}
}

func TestWorkerCacheDeduplicatesAndPersistsEvents(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "worker-state.json")
	cache := newWorkerCache("notifications", 100)
	events := []map[string]interface{}{
		{"type": "notification", "id": "n1", "message": "first"},
		{"type": "notification", "id": "n2", "message": "second"},
		{"type": "notification", "id": "n1", "message": "duplicate"},
	}
	if _, err := cache.addEvents(events, nil); err != nil {
		t.Fatalf("addEvents() error = %v", err)
	}
	if cache.nextSeq != 2 {
		t.Fatalf("nextSeq = %d, want 2", cache.nextSeq)
	}
	if err := saveWorkerCache(statePath, cache); err != nil {
		t.Fatalf("saveWorkerCache() error = %v", err)
	}

	loaded, err := loadWorkerCache(statePath, "notifications", 100)
	if err != nil {
		t.Fatalf("loadWorkerCache() error = %v", err)
	}
	got, latest, truncated := loaded.eventsSince(1, 10)
	if latest != 2 || truncated {
		t.Fatalf("eventsSince() latest=%v truncated=%v, want latest=2 truncated=false", latest, truncated)
	}
	if len(got) != 1 || got[0]["id"] != "n2" || workerEventSeq(got[0]) != 2 {
		t.Fatalf("eventsSince() events = %#v", got)
	}
}

func TestWorkerCacheRejectsStateForDifferentSource(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "worker-state.json")
	cache := newWorkerCache("notifications", 100)
	if err := saveWorkerCache(statePath, cache); err != nil {
		t.Fatalf("saveWorkerCache() error = %v", err)
	}
	_, err := loadWorkerCache(statePath, "search:xsh", 100)
	if err == nil || !strings.Contains(err.Error(), "worker state is for") {
		t.Fatalf("loadWorkerCache() error = %v, want source mismatch", err)
	}
}

func TestWorkerCacheRecordsPollHealth(t *testing.T) {
	cache := newWorkerCache("notifications", 100)
	cache.recordPoll(nil)
	if cache.digest()["last_error"] != "" {
		t.Fatalf("successful poll left last_error: %#v", cache.digest())
	}
	cache.recordPoll(errors.New("rate limited"))
	digest := cache.digest()
	if digest["last_error"] != "rate limited" || digest["poll_count"] != uint64(2) {
		t.Fatalf("unexpected digest: %#v", digest)
	}
}

func TestWorkerEventsEndpointReturnsOnlyDelta(t *testing.T) {
	cache := newWorkerCache("notifications", 100)
	if _, err := cache.addEvents([]map[string]interface{}{
		{"type": "notification", "id": "n1", "message": "first"},
		{"type": "notification", "id": "n2", "message": "second"},
		{"type": "notification", "id": "n3", "message": "third"},
	}, nil); err != nil {
		t.Fatalf("addEvents() error = %v", err)
	}

	server := httptest.NewServer(workerHTTPHandler(cache))
	defer server.Close()

	resp, err := http.Get(server.URL + "/events?since=1&limit=1")
	if err != nil {
		t.Fatalf("GET /events error = %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /events status = %d", resp.StatusCode)
	}
	var payload struct {
		Events    []map[string]interface{} `json:"events"`
		Count     int                      `json:"count"`
		Latest    uint64                   `json:"latest_seq"`
		NextSince uint64                   `json:"next_since"`
		HasMore   bool                     `json:"has_more"`
		Truncate  bool                     `json:"truncated"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode /events response: %v", err)
	}
	if payload.Count != 1 || payload.Latest != 3 || payload.NextSince != 2 || !payload.HasMore || payload.Truncate {
		t.Fatalf("unexpected /events payload: %#v", payload)
	}
	if payload.Events[0]["id"] != "n2" || workerEventSeq(payload.Events[0]) != 2 {
		t.Fatalf("unexpected delta event: %#v", payload.Events[0])
	}
}

func TestWorkerEventsEndpointRejectsInvalidSince(t *testing.T) {
	server := httptest.NewServer(workerHTTPHandler(newWorkerCache("notifications", 100)))
	defer server.Close()

	resp, err := http.Get(server.URL + "/events?since=abc")
	if err != nil {
		t.Fatalf("GET /events error = %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("GET /events status = %d, want %d", resp.StatusCode, http.StatusBadRequest)
	}
}

func TestWorkerPollDelayBacksOffAndCaps(t *testing.T) {
	base := 30 * time.Second
	if got := workerPollDelay(base, 0); got != base {
		t.Fatalf("delay without failures = %v, want %v", got, base)
	}
	if got := workerPollDelay(base, 1); got != time.Minute {
		t.Fatalf("delay after one failure = %v, want 1m", got)
	}
	if got := workerPollDelay(base, 100); got != 15*time.Minute {
		t.Fatalf("delay after many failures = %v, want 15m", got)
	}
}
