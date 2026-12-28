package queue

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"ticketrefactor/internal/model"
)

func path(dir string) string { return filepath.Join(dir, "queue.json") }

func withLock(dir string, fn func(*model.Queue) error) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	lockPath := filepath.Join(dir, "queue.lock")
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)

	q := model.Queue{SchemaVersion: 1, Jobs: []model.Job{}, DeadLetters: []model.Job{}}
	raw, err := os.ReadFile(path(dir))
	if err == nil {
		if err := json.Unmarshal(raw, &q); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if q.SchemaVersion == 0 {
		q.SchemaVersion = 1
	}
	if q.Jobs == nil {
		q.Jobs = []model.Job{}
	}
	if q.DeadLetters == nil {
		q.DeadLetters = []model.Job{}
	}
	if err := fn(&q); err != nil {
		return err
	}
	out, err := json.MarshalIndent(q, "", "  ")
	if err != nil {
		return err
	}
	tmp := path(dir) + ".tmp"
	if err := os.WriteFile(tmp, out, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path(dir))
}

func Enqueue(dir string, job model.Job) error {
	return withLock(dir, func(q *model.Queue) error {
		q.Jobs = append(q.Jobs, job)
		return nil
	})
}

func Update(dir string, fn func(*model.Queue) error) error {
	return withLock(dir, fn)
}

func Snapshot(dir string) (model.Queue, error) {
	var snap model.Queue
	err := withLock(dir, func(q *model.Queue) error {
		snap = *q
		snap.Jobs = append([]model.Job{}, q.Jobs...)
		snap.DeadLetters = append([]model.Job{}, q.DeadLetters...)
		return nil
	})
	return snap, err
}
