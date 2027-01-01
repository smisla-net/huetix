package owner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestMerchantReportAdmissionSingleSlotAndEntryBudget(t *testing.T) {
	invoke := func(ctx context.Context, next func(*gin.Context)) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "https://owner.example.org/report", nil).WithContext(ctx)
		merchantReportAdmission(c, next)
		return w
	}
	rejected := func(*gin.Context) { t.Error("rejected report reached project processing") }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if w := invoke(ctx, rejected); w.Code != 503 {
		t.Fatalf("cancelled report: %d", w.Code)
	}
	retained := make(chan context.Context, 1)
	unblock := make(chan struct{})
	done := make(chan int, 1)
	start := time.Now()
	go func(release <-chan struct{}) {
		w := invoke(context.Background(), func(c *gin.Context) {
			retained <- c.Request.Context()
			<-release
			c.Status(204)
			c.Writer.WriteHeaderNow()
		})
		done <- w.Code
	}(unblock)
	current := <-retained
	defer func() {
		if unblock != nil {
			close(unblock)
		}
	}()
	limit, ok := current.Deadline()
	if !ok || limit.Before(start.Add(merchantReportBudget)) || limit.After(time.Now().Add(merchantReportBudget)) {
		t.Fatalf("admission did not inherit entry budget: %v %v", limit, ok)
	}
	if w := invoke(context.Background(), rejected); w.Code != 503 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("busy report: %d %s", w.Code, w.Body)
	}
	close(unblock)
	unblock = nil
	if status := <-done; status != 204 {
		t.Fatalf("first report returned %d", status)
	}
	if current.Err() == nil {
		t.Fatal("completed admission did not cancel its context")
	}
	child, closeChild := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer closeChild()
	expected, _ := child.Deadline()
	w := invoke(child, func(c *gin.Context) {
		if got, ok := c.Request.Context().Deadline(); !ok || got != expected {
			t.Errorf("admission extended caller deadline: %v", got)
		}
		c.Status(204)
		c.Writer.WriteHeaderNow()
	})
	if w.Code != 204 {
		t.Fatalf("slot was not released: %d", w.Code)
	}
}
