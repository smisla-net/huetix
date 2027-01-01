package owner

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestPaymentReviewAdmissionSharesTwoNonblockingSlots(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	reviews := engine.Group("/:project_id", noStore)
	admit := newPaymentReviewAdmission()
	entered := make(chan struct{}, 6)
	release := make(chan struct{})
	ctx, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	paths := []string{"/payment-review", "/payment-review/bsc-usdt", "/payment-review/tron"}
	for _, path := range paths {
		reviews.GET(path, admit, func(c *gin.Context) {
			entered <- struct{}{}
			select {
			case <-release:
			case <-c.Request.Context().Done():
			}
			success(c, http.StatusOK, nil)
		})
	}
	request := func(ctx context.Context, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx))
		return w
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	w := request(canceled, "/known"+paths[2])
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Cache-Control") != "no-store" ||
		w.Header().Get("Retry-After") != "" || w.Header().Get("Content-Disposition") != "" ||
		w.Body.String() != `{"code":503,"error":{"code":"owner_unavailable"}}` {
		t.Fatalf("already canceled request did not fail closed: %d %v %s", w.Code, w.Header(), w.Body)
	}
	select {
	case <-entered:
		t.Fatal("already canceled request entered its handler")
	default:
	}
	// Both slots must still be available after rejecting cancellation.
	done := make(chan *httptest.ResponseRecorder, 2)
	go func() { done <- request(ctx, "/known"+paths[0]) }()
	go func() { done <- request(ctx, "/known"+paths[1]) }()
	for range 2 {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("two distinct review routes did not enter")
		}
	}
	for i, path := range paths {
		path = []string{"/known", "/missing"}[i%2] + path
		requestCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		w := request(requestCtx, path)
		cancel()
		if w.Code != http.StatusServiceUnavailable || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") ||
			w.Header().Get("Retry-After") != "2" || w.Header().Get("Cache-Control") != "no-store" ||
			w.Header().Get("Content-Disposition") != "" || w.Body.String() != `{"code":503,"error":{"code":"owner_unavailable"}}` {
			t.Fatalf("review overload not uniform or admitted to handler: %s %d %v %s", path, w.Code, w.Header(), w.Body)
		}
	}
	select {
	case <-entered:
		t.Fatal("a rejected request reached its handler")
	default:
	}
	close(release)
	for range 2 {
		select {
		case w := <-done:
			if w.Code != http.StatusOK {
				t.Fatalf("admitted review did not finish: %d", w.Code)
			}
		case <-ctx.Done():
			t.Fatal("admitted review did not release")
		}
	}
	w = request(ctx, "/known"+paths[2])
	if w.Code != http.StatusOK || w.Header().Get("Retry-After") != "" {
		t.Fatal("shared review slot not reusable")
	}
}

func TestPaymentReviewAdmissionReleasesSlotsOnPanic(t *testing.T) {
	engine := gin.New()
	engine.Use(gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, _ any) {
		c.AbortWithStatus(http.StatusInternalServerError)
	}))
	admit := newPaymentReviewAdmission()
	engine.GET("/panic", admit, func(c *gin.Context) { panic("fixture panic") })
	engine.GET("/read", admit, func(c *gin.Context) { c.Status(http.StatusOK) })
	for range 2 {
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/panic", nil))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("previous panic leaked a review slot: %d", w.Code)
		}
	}
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/read", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("review slot not reusable after panic unwind: %d", w.Code)
	}
}
