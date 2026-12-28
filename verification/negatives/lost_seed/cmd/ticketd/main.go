package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Ticket struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Status     string `json:"status"`
	WebhookURL string `json:"webhook_url"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

type Audit struct {
	ID       string `json:"id"`
	TicketID string `json:"ticket_id"`
	Action   string `json:"action"`
	From     string `json:"from"`
	To       string `json:"to"`
	At       string `json:"at"`
}

type Store struct {
	Tickets     []Ticket          `json:"tickets"`
	Audit       []Audit           `json:"audit"`
	Idempotency map[string]string `json:"idempotency"`
}

type App struct {
	mu      sync.Mutex
	dir     string
	store   Store
	client  *http.Client
	allowed map[string]map[string]bool
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

func newID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

func (a *App) path() string { return filepath.Join(a.dir, "store.json") }

func (a *App) load() error {
	if err := os.MkdirAll(a.dir, 0o755); err != nil {
		return err
	}
	raw, err := os.ReadFile(a.path())
	if errors.Is(err, os.ErrNotExist) {
		seed := filepath.Join("data", "seed.json")
		raw, err = os.ReadFile(seed)
		if errors.Is(err, os.ErrNotExist) {
			a.store = Store{Tickets: []Ticket{}, Audit: []Audit{}, Idempotency: map[string]string{}}
			return a.saveLocked()
		}
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &a.store); err != nil {
		return err
	}
	if a.store.Tickets == nil {
		a.store.Tickets = []Ticket{}
	}
	if a.store.Audit == nil {
		a.store.Audit = []Audit{}
	}
	if a.store.Idempotency == nil {
		a.store.Idempotency = map[string]string{}
	}
	return a.saveLocked()
}

func (a *App) saveLocked() error {
	raw, err := json.MarshalIndent(a.store, "", "  ")
	if err != nil {
		return err
	}
	tmp := a.path() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, a.path())
}

func (a *App) findLocked(id string) *Ticket {
	for i := range a.store.Tickets {
		if a.store.Tickets[i].ID == id {
			return &a.store.Tickets[i]
		}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *App) deliverWebhook(url string, payload any) {
	if strings.TrimSpace(url) == "" {
		return
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		log.Printf("webhook failed: %v", err)
		return
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /v1/tickets", a.createTicket)
	mux.HandleFunc("GET /v1/tickets", a.listTickets)
	mux.HandleFunc("GET /v1/tickets/{id}", a.getTicket)
	mux.HandleFunc("POST /v1/tickets/{id}/transition", a.transition)
	mux.HandleFunc("GET /v1/tickets/{id}/audit", a.audit)
	return mux
}

func (a *App) createTicket(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title      string `json:"title"`
		WebhookURL string `json:"webhook_url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || strings.TrimSpace(in.Title) == "" {
		writeJSON(w, 400, map[string]string{"error": "title is required"})
		return
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))

	a.mu.Lock()
	if key != "" {
		if id, ok := a.store.Idempotency[key]; ok {
			if t := a.findLocked(id); t != nil {
				cp := *t
				a.mu.Unlock()
				writeJSON(w, 200, cp)
				return
			}
		}
	}
	ts := now()
	t := Ticket{
		ID: newID("tkt_"), Title: strings.TrimSpace(in.Title), Status: "open",
		WebhookURL: strings.TrimSpace(in.WebhookURL), CreatedAt: ts, UpdatedAt: ts,
	}
	a.store.Tickets = append(a.store.Tickets, t)
	a.store.Audit = append(a.store.Audit, Audit{
		ID: newID("aud_"), TicketID: t.ID, Action: "create", From: "", To: "open", At: ts,
	})
	if key != "" {
		a.store.Idempotency[key] = t.ID
	}
	if err := a.saveLocked(); err != nil {
		a.mu.Unlock()
		writeJSON(w, 500, map[string]string{"error": "persist failed"})
		return
	}
	a.mu.Unlock()
	writeJSON(w, 201, t)
}

func (a *App) listTickets(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	out := append([]Ticket{}, a.store.Tickets...)
	a.mu.Unlock()
	writeJSON(w, 200, map[string]any{"tickets": out})
}

func (a *App) getTicket(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.mu.Lock()
	t := a.findLocked(id)
	var cp Ticket
	if t != nil {
		cp = *t
	}
	a.mu.Unlock()
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": "not found"})
		return
	}
	writeJSON(w, 200, cp)
}

func (a *App) transition(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		To string `json:"to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.To == "" {
		writeJSON(w, 400, map[string]string{"error": "to is required"})
		return
	}
	a.mu.Lock()
	t := a.findLocked(id)
	if t == nil {
		a.mu.Unlock()
		writeJSON(w, 404, map[string]string{"error": "not found"})
		return
	}
	if !a.allowed[t.Status][in.To] {
		a.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "invalid transition"})
		return
	}
	from := t.Status
	ts := now()
	t.Status = in.To
	t.UpdatedAt = ts
	a.store.Audit = append(a.store.Audit, Audit{
		ID: newID("aud_"), TicketID: t.ID, Action: "transition", From: from, To: in.To, At: ts,
	})
	cp := *t
	if err := a.saveLocked(); err != nil {
		a.mu.Unlock()
		writeJSON(w, 500, map[string]string{"error": "persist failed"})
		return
	}
	hook := cp.WebhookURL
	a.mu.Unlock()

	// Monolith delivers the callback inline, so a slow receiver delays the write response.
	a.deliverWebhook(hook, map[string]any{
		"event_id":    newID("evt_"),
		"ticket_id":   cp.ID,
		"from":        from,
		"to":          cp.Status,
		"occurred_at": ts,
	})
	writeJSON(w, 200, cp)
}

func (a *App) audit(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.mu.Lock()
	t := a.findLocked(id)
	events := []Audit{}
	for _, e := range a.store.Audit {
		if e.TicketID == id {
			events = append(events, e)
		}
	}
	a.mu.Unlock()
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": "not found"})
		return
	}
	writeJSON(w, 200, map[string]any{"events": events})
}

func main() {
	dir := os.Getenv("DATA_DIR")
	if dir == "" {
		dir = "data"
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	app := &App{
		dir: dir,
		client: &http.Client{Timeout: 3 * time.Second},
		allowed: map[string]map[string]bool{
			"open":        {"in_progress": true},
			"in_progress": {"resolved": true},
			"resolved":    {"closed": true},
		},
	}
	if err := app.load(); err != nil {
		log.Fatal(err)
	}
	addr := ":" + port
	log.Printf("ticketd listening on %s data=%s", addr, dir)
	log.Fatal(http.ListenAndServe(addr, app.routes()))
}
