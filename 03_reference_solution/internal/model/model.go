package model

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

type Job struct {
	EventID       string         `json:"event_id"`
	TicketID      string         `json:"ticket_id"`
	URL           string         `json:"url"`
	Payload       map[string]any `json:"payload"`
	Attempts      int            `json:"attempts"`
	NextAttemptMS int64          `json:"next_attempt_unix_ms"`
	LastError     string         `json:"last_error"`
	Status        string         `json:"status"`
}

type Queue struct {
	SchemaVersion int   `json:"schema_version"`
	Jobs          []Job `json:"jobs"`
	DeadLetters   []Job `json:"dead_letters"`
}
