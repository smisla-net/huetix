package tonsource

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
)

// LoadConfiguredSource is the shared file decoder for stock TON and its
// advisory reserve check. It never contacts a provider.
func LoadConfiguredSource(path string) (*Client, error) {
	if path == "" {
		return nil, nil
	}
	const maxSize = 8192
	stat, err := os.Stat(path)
	if err != nil || !stat.Mode().IsRegular() {
		return nil, errors.New("TON source configuration file unavailable")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("TON source configuration file unavailable")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil || len(raw) > maxSize {
		return nil, errors.New("TON source configuration refused")
	}
	var obj struct {
		Endpoint        string `json:"endpoint"`
		APIKey          string `json:"api_key"`
		QuickNodeXToken string `json:"quicknode_x_token"`
		Profile         string `json:"profile"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var extra any
	if dec.Decode(&obj) != nil || dec.Decode(&extra) != io.EOF || (obj.APIKey == "" && obj.QuickNodeXToken == "") ||
		!strings.HasPrefix(obj.Endpoint, "https://") {
		return nil, errors.New("TON source configuration refused")
	}
	s, err := NewClient(Config{
		Endpoint: obj.Endpoint, APIKey: obj.APIKey, QuickNodeXToken: obj.QuickNodeXToken, Profile: obj.Profile,
	})
	if err != nil {
		return nil, errors.New("TON source configuration refused")
	}
	return s, nil
}
