package owner

import (
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// The private lookup is scoped to one router. Keep only the minimum fields
// needed for failure receipts, never paths, headers, clients or credentials.
type failureJournal struct {
	mu    sync.Mutex
	items [512]failureReceipt
	next  int
}
type failureReceipt struct {
	id      string
	At      time.Time `json:"at"`
	Status  int       `json:"status"`
	Elapsed int64     `json:"elapsed_ms"`
}

// ObserveHTTPFailure receives only failures from stock server diagnostics.
// Admission is bounded and never waits for a simultaneous operator lookup.
func (s *Service) ObserveHTTPFailure(id string, status int, duration time.Duration) {
	if !contactRequestID.MatchString(id) || duration < 0 || !s.failures.mu.TryLock() {
		return
	}
	defer s.failures.mu.Unlock()
	s.failures.items[s.failures.next] = failureReceipt{id: id, At: time.Now().UTC(), Status: status, Elapsed: duration.Milliseconds()}
	s.failures.next = (s.failures.next + 1) % len(s.failures.items)
}

func (s *Service) lookupFailure(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	var request struct {
		ID  string `json:"id"`
		Day string `json:"day"`
	}
	if !decode(c, &request) || !contactRequestID.MatchString(request.ID) {
		invalid(c)
		return
	}
	from, err := time.Parse(time.DateOnly, request.Day)
	if err != nil {
		invalid(c)
		return
	}
	to := from.AddDate(0, 0, 1)
	var hit *failureReceipt
	s.failures.mu.Lock()
	for _, row := range s.failures.items {
		if row.id == request.ID && !row.At.Before(from) && row.At.Before(to) {
			hit = &row
			break
		}
	}
	s.failures.mu.Unlock()
	success(c, http.StatusOK, gin.H{"result": hit})
}
