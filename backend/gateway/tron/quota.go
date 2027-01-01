package tron

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

const (
	maxProviderRetryAfter = 24 * time.Hour
	quotaExceedWords      = `\bexceed(?:s|ed)?\b`
	maxQuotaErrorBody     = 2048
	quotaBodyReadTime     = 50 * time.Millisecond
)

var (
	dailyQuota        = regexp.MustCompile(`(?i)\bdaily\s+(?:(?:request|api|account|credit|rate|query)\s+){0,2}(?:limits?|limitations?|requests?|quota|credits?|usage|queries|allowance|budget|cap)\b`)
	quotaExhausted    = regexp.MustCompile(`(?i)` + quotaExceedWords + `|\bexhausted\b`)
	dailyMarker       = regexp.MustCompile(`(?i)\bdaily\b`)
	observedCreditCap = regexp.MustCompile(`(?:^|[^\w.+-])3000000(?:$|[^\w.]|\.(?:$|[^0-9]))`)
	exceeded          = regexp.MustCompile(`(?i)` + quotaExceedWords)
	quotaClauseBreak  = regexp.MustCompile(`[;\n]|\.\s+`)
	negativeQuota     = regexp.MustCompile(`(?i)\b(?:not|never)\s+(?:(?:yet|currently|been)\s+){0,3}(?:exceed(?:s|ed)?|exhausted)\b`)
	shortQuota        = regexp.MustCompile(`(?i)\b(?:qps|tps|rps|per[-\s]+(?:\d+[-\s]+)?(?:seconds?|minutes?|hours?)|(?:second|minute|hour)ly)\b|/\s*(?:s|sec|m|min|h|hr)\b`)
)

func providerRetryAfter(resp *http.Response, now time.Time, cancelQuotaRead context.CancelFunc) time.Duration {
	var delay time.Duration
	retry := resp.Header.Get("Retry-After")
	if seconds, err := strconv.ParseInt(retry, 10, 64); err == nil && seconds > 0 {
		delay = time.Duration(min(seconds, int64(maxProviderRetryAfter/time.Second))) * time.Second
	} else if until, err := http.ParseTime(retry); err == nil {
		delay = until.Sub(now)
	}
	delay = max(0, min(delay, maxProviderRetryAfter))

	// Only the pinned HTTPS origin enables this interpretation. An unrecognized
	// or slow body falls back to ordinary backpressure and cannot extend it.
	reset := now.UTC().Truncate(maxProviderRetryAfter).Add(maxProviderRetryAfter)
	if resp.StatusCode == http.StatusTooManyRequests && cancelQuotaRead != nil &&
		delay < reset.Sub(now) && resp.ContentLength != 0 && resp.ContentLength <= maxQuotaErrorBody &&
		readDailyQuota(resp.Body, cancelQuotaRead) {
		return reset.Sub(now)
	}
	return delay
}

func readDailyQuota(body io.Reader, cancel context.CancelFunc) bool {
	// Bound body time separately from the request. Headers alone already
	// establish the 429, so cancellation here still returns a typed denial.
	timer := time.AfterFunc(quotaBodyReadTime, cancel)
	defer timer.Stop()
	data, err := io.ReadAll(io.LimitReader(body, maxQuotaErrorBody+1))
	if err != nil || len(data) > maxQuotaErrorBody {
		return false
	}
	doc, err := object(data)
	if err != nil {
		return false
	}
	msg, upper := doc["Error"]
	lowerMsg, lower := doc["error"]
	if upper && lower {
		return false
	}
	if lower {
		msg = lowerMsg
	}
	hint, ok := msg.(string)
	if !ok || shortQuota.MatchString(hint) {
		return false
	}
	for _, clause := range quotaClauseBreak.Split(hint, -1) {
		if negativeQuota.MatchString(clause) {
			continue
		}
		if dailyQuota.MatchString(clause) && quotaExhausted.MatchString(clause) {
			return true
		}
		// The singleton Error envelope also uses abbreviated or bare daily
		// wording with the observed credit cap. Keep that shape narrow.
		if upper && len(doc) == 1 && dailyMarker.MatchString(clause) &&
			exceeded.MatchString(clause) && observedCreditCap.MatchString(clause) {
			return true
		}
	}
	return false
}
