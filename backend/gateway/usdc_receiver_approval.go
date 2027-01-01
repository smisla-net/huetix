package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strings"
)

// The operator supplies evidence of a receiver that was qualified to accept
// the typed USDC payload for this exact project, URL and existing key. The
// app never contacts a merchant as a side effect of setup, and a user's
// checkbox alone is insufficient to qualify a recipient.
type usdcReceiverKey struct{ Project, Destination, KeySHA256 string }
type usdcReceiverApprovals map[usdcReceiverKey]struct{}

func (a usdcReceiverApprovals) admits(project, destination, key string) bool {
	sum := sha256.Sum256([]byte(key))
	_, ok := a[usdcReceiverKey{project, destination, hex.EncodeToString(sum[:])}]
	return ok
}

func readUSDCReceiverApprovals(file string) (usdcReceiverApprovals, error) {
	if file == "" {
		return nil, nil
	}
	raw, err := readRPCConfigFile(file)
	if err != nil {
		return nil, errors.New("USDC receiver qualification file unavailable")
	}
	var rows []struct {
		Project     string `json:"project_id"`
		Destination string `json:"destination"`
		KeySHA256   string `json:"key_sha256"`
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&rows) != nil || len(rows) == 0 || len(rows) > 32 || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("USDC receiver qualification refused")
	}
	out := make(usdcReceiverApprovals, len(rows))
	projectID := regexp.MustCompile("^prj_[0-9a-f]{32}$")
	sha := regexp.MustCompile("^[0-9a-f]{64}$")
	for _, r := range rows {
		u, err := url.Parse(r.Destination)
		if !projectID.MatchString(r.Project) || !sha.MatchString(r.KeySHA256) || err != nil ||
			u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return nil, errors.New("USDC receiver qualification refused")
		}
		entry := usdcReceiverKey{r.Project, r.Destination, r.KeySHA256}
		if _, dup := out[entry]; dup {
			return nil, errors.New("USDC receiver qualification refused")
		}
		out[entry] = struct{}{}
	}
	return out, nil
}
