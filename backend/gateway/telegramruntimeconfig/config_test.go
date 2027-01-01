package telegramruntimeconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestDisabledNeverRequiresUsableSecretPaths(t *testing.T) {
	v, err := Load(Config{VaultKeyPath: "no-secret-should-be-read", SharedBotTokenPath: "/a/nonexistent/file", SharedBotGeneration: -4})
	if err != nil || v.Enabled || v.SharedBot.ID != 0 {
		t.Fatal("disabled input must not load anything")
	}
}

func TestConfigRedactsCredentialArgumentsEverywhere(t *testing.T) {
	const banned = "hidden-config-string"
	c := Config{VaultKeyPath: "/a/" + banned, SharedBotTokenPath: "/b/" + banned, SharedBotGeneration: 42}
	j, err := json.Marshal(c)
	if err != nil || string(j) != `{"enabled":false}` {
		t.Fatal("config serialized unrelated data")
	}
	for _, f := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		if strings.Contains(fmt.Sprintf(f, c), banned) {
			t.Fatal("private config appeared in formatting")
		}
	}
	c.Enabled = true
	if _, err := Load(c); !errors.Is(err, ErrConfig) || strings.Contains(err.Error(), banned) {
		t.Fatal("configuration failure unredacted")
	}
}
