package cmd

import (
	"errors"
	"github.com/jackc/pgx/v5"
	"net/url"
	"strconv"
	"strings"
)

var errLocalPeerConfig = errors.New("local peer configuration refused")

func localPeerConfig(raw, socket string, port uint16, database string) (*pgx.ConnConfig, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "localhost" || u.User == nil ||
		u.User.Username() == "" || u.Fragment != "" || u.Path != "/"+database {
		return nil, errLocalPeerConfig
	}
	pass, ok := u.User.Password()
	q, err := url.ParseQuery(u.RawQuery)
	if !ok || pass == "" || err != nil || len(q) != 3 || q.Get("host") != socket ||
		q.Get("port") != strconv.Itoa(int(port)) || q.Get("sslmode") != "disable" {
		return nil, errLocalPeerConfig
	}
	for _, key := range []string{"host", "port", "sslmode"} {
		if len(q[key]) != 1 {
			return nil, errLocalPeerConfig
		}
	}
	q.Set("passfile", "/dev/null")
	q.Set("connect_timeout", "3")
	u.RawQuery = q.Encode()
	c, err := pgx.ParseConfig(u.String())
	if err != nil || c.Host != socket || c.Port != port || c.Database != database || c.User != u.User.Username() ||
		c.Password != pass || len(c.Fallbacks) != 0 || c.TLSConfig != nil {
		return nil, errLocalPeerConfig
	}
	c.RuntimeParams = map[string]string{"search_path": "public", "application_name": "huetix-pg-dev-ui"}
	c.DefaultQueryExecMode = pgx.QueryExecModeExec
	// Do not inherit a service, password-file, TLS or environment-driven
	// transport. Lookups above compared against the protected local target.
	return c, nil
}
