package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/benoitpetit/xsh/core"
	"github.com/benoitpetit/xsh/display"
	"github.com/spf13/cobra"
)

const workerStateVersion = 1

var (
	workerInterval   int
	workerStateFile  string
	workerEventsFile string
	workerListenAddr string
	workerRetention  int
)

// workerCmd runs a resilient polling worker and exposes only compact deltas.
var workerCmd = &cobra.Command{
	Use:   "worker [source] [source-args...]",
	Short: "Run a persistent worker that caches new X events",
	Long: `Run a persistent worker that polls one xsh source, deduplicates events
across restarts, appends them to an NDJSON event log, and exposes compact
delta responses over HTTP.

This moves polling out of an AI agent's context. Consumers can call /digest or
/events?since=<seq> and only pay tokens for events that are actually new.

Sources:
  feed              Home timeline
  search <query>    Search results
  user <handle>     User's tweets
  notifications     Notification events

Examples:
  xsh worker notifications --state-file /data/state.json --events-file /data/events.ndjson --listen :8081
  xsh worker search "xsh" --interval 60 --state-file /data/search-state.json --listen :8081

HTTP endpoints:
  GET /healthz              Worker health
  GET /digest               Compact worker and cache status
  GET /events?since=0       Events after a sequence number`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runWorker(args[0], args[1:])
	},
}

type workerDiskState struct {
	Version       int                      `json:"version"`
	SourceKey     string                   `json:"source_key"`
	NextSeq       uint64                   `json:"next_seq"`
	Seen          map[string]uint64        `json:"seen"`
	Events        []map[string]interface{} `json:"events"`
	PollCount     uint64                   `json:"poll_count"`
	LastPollAt    string                   `json:"last_poll_at,omitempty"`
	LastSuccessAt string                   `json:"last_success_at,omitempty"`
	LastError     string                   `json:"last_error,omitempty"`
}

type workerCache struct {
	mu            sync.RWMutex
	sourceKey     string
	retention     int
	nextSeq       uint64
	seen          map[string]uint64
	events        []map[string]interface{}
	pollCount     uint64
	lastPollAt    string
	lastSuccessAt string
	lastError     string
	startedAt     time.Time
}

func newWorkerCache(sourceKey string, retention int) *workerCache {
	if retention < 10 {
		retention = 10
	}
	return &workerCache{
		sourceKey: sourceKey,
		retention: retention,
		nextSeq:   0,
		seen:      make(map[string]uint64),
		events:    make([]map[string]interface{}, 0),
		startedAt: time.Now().UTC(),
	}
}

func loadWorkerCache(path, sourceKey string, retention int) (*workerCache, error) {
	cache := newWorkerCache(sourceKey, retention)
	if path == "" {
		return cache, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cache, nil
	}
	if err != nil {
		return nil, err
	}
	var state workerDiskState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("read worker state %s: %w", path, err)
	}
	if state.Version != workerStateVersion {
		return nil, fmt.Errorf("unsupported worker state version %d", state.Version)
	}
	if state.SourceKey != sourceKey {
		return nil, fmt.Errorf("worker state is for %q, not %q", state.SourceKey, sourceKey)
	}
	cache.nextSeq = state.NextSeq
	cache.seen = state.Seen
	if cache.seen == nil {
		cache.seen = make(map[string]uint64)
	}
	cache.events = state.Events
	if cache.events == nil {
		cache.events = make([]map[string]interface{}, 0)
	}
	cache.pollCount = state.PollCount
	cache.lastPollAt = state.LastPollAt
	cache.lastSuccessAt = state.LastSuccessAt
	cache.lastError = state.LastError
	cache.trimLocked()
	return cache, nil
}

func (c *workerCache) snapshotLocked() workerDiskState {
	events := make([]map[string]interface{}, len(c.events))
	copy(events, c.events)
	seen := make(map[string]uint64, len(c.seen))
	for id, seq := range c.seen {
		seen[id] = seq
	}
	return workerDiskState{
		Version:       workerStateVersion,
		SourceKey:     c.sourceKey,
		NextSeq:       c.nextSeq,
		Seen:          seen,
		Events:        events,
		PollCount:     c.pollCount,
		LastPollAt:    c.lastPollAt,
		LastSuccessAt: c.lastSuccessAt,
		LastError:     c.lastError,
	}
}

func (c *workerCache) snapshot() workerDiskState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.snapshotLocked()
}

func saveWorkerCache(path string, cache *workerCache) error {
	if path == "" {
		return nil
	}
	data, err := json.Marshal(cache.snapshot())
	if err != nil {
		return err
	}
	return core.WriteFileAtomic(path, data, 0600)
}

func workerEventSeq(event map[string]interface{}) uint64 {
	switch seq := event["seq"].(type) {
	case uint64:
		return seq
	case float64:
		return uint64(seq)
	case json.Number:
		parsed, _ := strconv.ParseUint(seq.String(), 10, 64)
		return parsed
	default:
		return 0
	}
}

func (c *workerCache) trimLocked() {
	if len(c.events) > c.retention {
		c.events = append([]map[string]interface{}(nil), c.events[len(c.events)-c.retention:]...)
	}
	if len(c.seen) > c.retention*2 {
		seen := make(map[string]uint64, len(c.events))
		for _, event := range c.events {
			id, _ := event["id"].(string)
			seq := workerEventSeq(event)
			if id != "" && seq != 0 {
				seen[id] = seq
			}
		}
		c.seen = seen
	}
}

func (c *workerCache) addEvents(events []map[string]interface{}, eventLog *json.Encoder) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var firstErr error
	added := 0
	for _, raw := range events {
		id, _ := raw["id"].(string)
		if id == "" {
			continue
		}
		if _, ok := c.seen[id]; ok {
			continue
		}
		candidateSeq := c.nextSeq + 1
		event := make(map[string]interface{}, len(raw)+2)
		for key, value := range raw {
			event[key] = value
		}
		event["seq"] = candidateSeq
		event["source"] = c.sourceKey
		if eventLog != nil {
			if err := eventLog.Encode(event); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
		}
		c.nextSeq = candidateSeq
		c.seen[id] = c.nextSeq
		c.events = append(c.events, event)
		added++
	}
	c.trimLocked()
	return added, firstErr
}

func (c *workerCache) recordPoll(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339)
	c.pollCount++
	c.lastPollAt = now
	if err == nil {
		c.lastSuccessAt = now
		c.lastError = ""
	} else {
		c.lastError = err.Error()
	}
}

func (c *workerCache) eventsSince(since uint64, limit int) ([]map[string]interface{}, uint64, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if limit <= 0 {
		limit = 100
	}
	result := make([]map[string]interface{}, 0, min(limit, len(c.events)))
	truncated := false
	for i, event := range c.events {
		seq := workerEventSeq(event)
		if i == 0 && since > 0 && seq > since+1 {
			truncated = true
		}
		if seq <= since {
			continue
		}
		if len(result) >= limit {
			break
		}
		result = append(result, event)
	}
	return result, c.nextSeq, truncated
}

func (c *workerCache) digest() map[string]interface{} {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return map[string]interface{}{
		"source":          c.sourceKey,
		"latest_seq":      c.nextSeq,
		"events_retained": len(c.events),
		"poll_count":      c.pollCount,
		"last_poll_at":    c.lastPollAt,
		"last_success_at": c.lastSuccessAt,
		"last_error":      c.lastError,
		"uptime_seconds":  int(time.Since(c.startedAt).Seconds()),
	}
}

func (c *workerCache) seenIDs() map[string]bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	seen := make(map[string]bool, len(c.seen))
	for id := range c.seen {
		seen[id] = true
	}
	return seen
}

func validateWorkerSource(source string, args []string) error {
	switch source {
	case "feed", "notifications":
		return nil
	case "search":
		if len(args) == 0 || strings.TrimSpace(strings.Join(args, " ")) == "" {
			return fmt.Errorf("search requires a query argument")
		}
		return nil
	case "user":
		if len(args) == 0 || strings.TrimSpace(args[0]) == "" {
			return fmt.Errorf("user requires a handle argument")
		}
		return nil
	default:
		return fmt.Errorf("unknown source: %s", source)
	}
}

func workerSourceKey(source string, args []string) string {
	if len(args) == 0 {
		return source
	}
	return source + ":" + strings.Join(args, " ")
}

func collectWorkerEvents(client *core.XClient, source string, args []string, seen map[string]bool) ([]map[string]interface{}, error) {
	var output strings.Builder
	encoder := json.NewEncoder(&output)
	fetchErr := streamOnce(client, source, args, seen, encoder)

	events := make([]map[string]interface{}, 0)
	decoder := json.NewDecoder(strings.NewReader(output.String()))
	for {
		var event map[string]interface{}
		if err := decoder.Decode(&event); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return events, fmt.Errorf("decode streamed event: %w", err)
		}
		events = append(events, event)
	}
	return events, fetchErr
}

func runWorker(source string, sourceArgs []string) error {
	if err := validateWorkerSource(source, sourceArgs); err != nil {
		return err
	}
	if workerInterval < 10 {
		workerInterval = 10
	}
	if workerRetention < 10 {
		workerRetention = 10
	}

	client, err := getClient("")
	if err != nil {
		fmt.Fprintln(runtimeError(), display.Error(err.Error()))
		abortCommand(core.ExitAuthError)
		return nil
	}
	defer client.Close()

	sourceKey := workerSourceKey(source, sourceArgs)
	cache, err := loadWorkerCache(workerStateFile, sourceKey, workerRetention)
	if err != nil {
		return err
	}

	var eventLog *json.Encoder
	var eventFile *os.File
	if workerEventsFile != "" {
		if err := core.EnsurePrivateDir(filepath.Dir(workerEventsFile)); err != nil {
			return fmt.Errorf("prepare worker events directory: %w", err)
		}
		eventFile, err = os.OpenFile(workerEventsFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return fmt.Errorf("open worker events file: %w", err)
		}
		if err := eventFile.Chmod(0600); err != nil {
			_ = eventFile.Close()
			return fmt.Errorf("protect worker events file: %w", err)
		}
		defer eventFile.Close()
		eventLog = json.NewEncoder(eventFile)
	}

	var server *http.Server
	if workerListenAddr != "" {
		server, err = startWorkerHTTPServer(workerListenAddr, cache)
		if err != nil {
			return err
		}
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = server.Shutdown(ctx)
		}()
		fmt.Fprintln(runtimeError(), display.Muted(fmt.Sprintf("Worker API listening on %s", workerListenAddr)))
	}

	seen := cache.seenIDs()
	stateDirty := false

	poll := func() error {
		events, fetchErr := collectWorkerEvents(client, source, sourceArgs, seen)
		pollErr := fetchErr
		added, err := cache.addEvents(events, eventLog)
		if err != nil {
			fmt.Fprintln(runtimeError(), display.Error(fmt.Sprintf("Worker cache error: %v", err)))
			pollErr = errors.Join(pollErr, err)
		}
		if added > 0 {
			stateDirty = true
		}
		cache.recordPoll(pollErr)
		seen = cache.seenIDs()
		if stateDirty {
			if err := saveWorkerCache(workerStateFile, cache); err != nil {
				fmt.Fprintln(runtimeError(), display.Error(fmt.Sprintf("Worker state save error: %v", err)))
				pollErr = errors.Join(pollErr, err)
			} else {
				stateDirty = false
			}
		}
		if pollErr != nil {
			fmt.Fprintln(runtimeError(), display.Muted(fmt.Sprintf("Worker poll failed; will retry: %v", pollErr)))
		}
		return pollErr
	}

	baseInterval := time.Duration(workerInterval) * time.Second
	fmt.Fprintln(runtimeError(), display.Muted(fmt.Sprintf("Worker streaming %s every %ds (Ctrl+C to stop)...", sourceKey, workerInterval)))
	consecutiveFailures := 0
	if poll() != nil {
		consecutiveFailures = 1
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	timer := time.NewTimer(workerPollDelay(baseInterval, consecutiveFailures))
	defer timer.Stop()

	for {
		select {
		case <-sigCh:
			fmt.Fprintln(runtimeError(), display.Muted("\nWorker stopped."))
			return nil
		case <-runtimeContext().Done():
			return runtimeContext().Err()
		case <-timer.C:
			if poll() != nil {
				consecutiveFailures++
			} else {
				consecutiveFailures = 0
			}
			timer.Reset(workerPollDelay(baseInterval, consecutiveFailures))
		}
	}
}

func workerPollDelay(base time.Duration, consecutiveFailures int) time.Duration {
	if consecutiveFailures <= 0 {
		return base
	}
	const maxDelay = 15 * time.Minute
	delay := base
	for i := 0; i < consecutiveFailures; i++ {
		if delay >= maxDelay/2 {
			return maxDelay
		}
		delay *= 2
	}
	if delay > maxDelay {
		return maxDelay
	}
	return delay
}

func workerHTTPHandler(cache *workerCache) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeWorkerJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
	})
	mux.HandleFunc("/digest", func(w http.ResponseWriter, _ *http.Request) {
		writeWorkerJSON(w, http.StatusOK, cache.digest())
	})
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		since := uint64(0)
		if raw := r.URL.Query().Get("since"); raw != "" {
			parsed, err := strconv.ParseUint(raw, 10, 64)
			if err != nil {
				writeWorkerJSON(w, http.StatusBadRequest, map[string]interface{}{"error": "since must be an unsigned integer"})
				return
			}
			since = parsed
		}
		limit := 100
		if raw := r.URL.Query().Get("limit"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 {
				writeWorkerJSON(w, http.StatusBadRequest, map[string]interface{}{"error": "limit must be a positive integer"})
				return
			}
			limit = min(parsed, 500)
		}
		events, latest, truncated := cache.eventsSince(since, limit)
		nextSince := since
		if len(events) > 0 {
			nextSince = workerEventSeq(events[len(events)-1])
		}
		writeWorkerJSON(w, http.StatusOK, map[string]interface{}{
			"events":     events,
			"count":      len(events),
			"latest_seq": latest,
			"next_since": nextSince,
			"has_more":   nextSince < latest,
			"truncated":  truncated,
		})
	})
	return mux
}

func startWorkerHTTPServer(addr string, cache *workerCache) (*http.Server, error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", addr, err)
	}
	server := &http.Server{Handler: workerHTTPHandler(cache), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(runtimeError(), display.Error(fmt.Sprintf("Worker API error: %v", err)))
		}
	}()
	return server, nil
}

func writeWorkerJSON(w http.ResponseWriter, status int, payload map[string]interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func init() {
	rootCmd.AddCommand(workerCmd)
	workerCmd.Flags().IntVar(&workerInterval, "interval", 60, "Polling interval in seconds (minimum 10)")
	workerCmd.Flags().StringVar(&workerStateFile, "state-file", "", "Path to persistent dedupe/cache state JSON")
	workerCmd.Flags().StringVar(&workerEventsFile, "events-file", "", "Path to append the full NDJSON event log")
	workerCmd.Flags().StringVar(&workerListenAddr, "listen", "", "HTTP listen address for /digest and /events (for example :8081)")
	workerCmd.Flags().IntVar(&workerRetention, "retention", 1000, "Maximum events retained in the in-memory/API cache")
}
