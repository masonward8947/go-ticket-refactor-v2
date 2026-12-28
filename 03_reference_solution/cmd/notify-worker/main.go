package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"ticketrefactor/internal/model"
	"ticketrefactor/internal/queue"
)

const maxAttempts = 4

func backoff(attempts int) time.Duration {
	// attempts is the count after the failed try: 1 -> 200ms, 2 -> 400ms, 3 -> 800ms
	d := 200 * time.Millisecond
	for i := 1; i < attempts; i++ {
		d *= 2
	}
	return d
}

func deliver(client *http.Client, job model.Job) error {
	body, _ := json.Marshal(job.Payload)
	req, err := http.NewRequest(http.MethodPost, job.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New(resp.Status)
	}
	return nil
}

func processOne(dir string, client *http.Client) bool {
	var picked *model.Job
	nowMS := time.Now().UnixMilli()
	err := queue.Update(dir, func(q *model.Queue) error {
		for i := range q.Jobs {
			if q.Jobs[i].Status == "pending" && q.Jobs[i].NextAttemptMS <= nowMS {
				cp := q.Jobs[i]
				picked = &cp
				q.Jobs[i].Status = "delivering"
				return nil
			}
		}
		return nil
	})
	if err != nil || picked == nil {
		return false
	}
	err = deliver(client, *picked)
	_ = queue.Update(dir, func(q *model.Queue) error {
		idx := -1
		for i := range q.Jobs {
			if q.Jobs[i].EventID == picked.EventID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return nil
		}
		job := q.Jobs[idx]
		if err == nil {
			q.Jobs = append(q.Jobs[:idx], q.Jobs[idx+1:]...)
			return nil
		}
		job.Attempts++
		job.LastError = err.Error()
		if job.Attempts >= maxAttempts {
			job.Status = "dead"
			q.DeadLetters = append(q.DeadLetters, job)
			q.Jobs = append(q.Jobs[:idx], q.Jobs[idx+1:]...)
			return nil
		}
		job.Status = "pending"
		job.NextAttemptMS = time.Now().Add(backoff(job.Attempts)).UnixMilli()
		q.Jobs[idx] = job
		return nil
	})
	return true
}

func recoverDelivering(dir string) {
	_ = queue.Update(dir, func(q *model.Queue) error {
		for i := range q.Jobs {
			if q.Jobs[i].Status == "delivering" {
				q.Jobs[i].Status = "pending"
			}
		}
		return nil
	})
}

func main() {
	dir := os.Getenv("DATA_DIR")
	if dir == "" {
		dir = "data"
	}
	port := os.Getenv("NOTIFY_PORT")
	if port == "" {
		port = "8081"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Fatal(err)
	}
	recoverDelivering(dir)
	client := &http.Client{Timeout: 1500 * time.Millisecond}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /internal/v1/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","schema_version":1}`))
	})
	srv := &http.Server{Addr: ":" + port, Handler: mux}
	go func() {
		log.Printf("notify-worker health on %s", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	var stopping atomic.Bool
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-ch
		stopping.Store(true)
	}()

	deadline := time.Time{}
	for {
		worked := processOne(dir, client)
		if stopping.Load() {
			if deadline.IsZero() {
				deadline = time.Now().Add(4 * time.Second)
			}
			// Drain jobs that are due now. Leave future backoff jobs persisted.
			if !worked {
				snap, err := queue.Snapshot(dir)
				due := false
				if err == nil {
					nowMS := time.Now().UnixMilli()
					for _, j := range snap.Jobs {
						if j.Status == "pending" && j.NextAttemptMS <= nowMS {
							due = true
							break
						}
					}
				}
				if !due || time.Now().After(deadline) {
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					_ = srv.Shutdown(ctx)
					cancel()
					return
				}
			}
			continue
		}
		if !worked {
			time.Sleep(80 * time.Millisecond)
		}
	}
}
