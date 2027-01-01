package owner

import "github.com/gin-gonic/gin"

// Share two slots across the three review routes on the owner engine.
// Mount calls this once after the in-memory owner/CSRF middleware and
// before any handler performs a project authorization query.
func newPaymentReviewAdmission() gin.HandlerFunc {
	slots := make(chan struct{}, 2)
	return func(c *gin.Context) {
		// An already canceled request must not consume a slot or reach SQL.
		if c.Request.Context().Err() != nil {
			c.Abort()
			unavailable(c)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
			c.Next()
		default:
			c.Abort()
			c.Header("Retry-After", "2")
			unavailable(c)
		}
	}
}
