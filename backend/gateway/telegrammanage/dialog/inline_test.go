package dialog

import (
	"strings"
	"testing"
)

func TestNativeSearchNormalization(t *testing.T) {
	wire := `{"update_id":2,"inline_query":{"id":"query1","from":{"id":23,"is_bot":false,"first_name":"Unused"},"query":"orders?status=waiting&search=  Север","offset":"","chat_type":"sender"}}`
	norm, ok := MinimalUpdate([]byte(wire), 4)
	u, good := parseUpdate(norm, 4)
	if !ok || !good || u.query == nil || u.query.term != "Север" || u.query.status != "waiting" || strings.Contains(string(norm), "Unused") {
		t.Fatalf("normalization %s", norm)
	}
	for _, bad := range []string{
		strings.Replace(wire, "sender", "private", 1), strings.Replace(wire, "sender", "group", 1),
		strings.Replace(wire, `"chat_type":"sender"`, `"location":{"latitude":1}`, 1),
		strings.Replace(wire, `"offset":""`, `"offset":"50"`, 1),
		strings.Replace(wire, "waiting", "unknown", 1), strings.Replace(wire, "Север", strings.Repeat("я", 129), 1),
	} {
		raw, _ := MinimalUpdate([]byte(bad), 4)
		u, _ := parseUpdate(raw, 4)
		if u.query != nil || strings.Contains(string(raw), "search=") {
			t.Fatalf("untrusted query retained: %s", raw)
		}
	}
}
func TestViaBotSelectorsAndRichCallbacks(t *testing.T) {
	cmd := "/" + opaque("project")
	via := `"via_bot":{"id":4,"is_bot":true},`
	msg := strings.Replace(string(fixtureUpdate(12, 23, cmd, "")), `"text":`, via+`"text":`, 1)
	normalized, ok := MinimalUpdate([]byte(msg), 4)
	parsed, valid := parseUpdate(normalized, 4)
	if !ok || !valid || parsed.selection != cmd[1:] {
		t.Fatal("selection did not survive normalization")
	}
	for _, bad := range []string{
		strings.Replace(msg, via, "", 1), strings.Replace(msg, `"id":4`, `"id":45`, 1),
		strings.Replace(msg, cmd, "/orders", 1), strings.Replace(msg, via, via+`"forward_origin":{},`, 1),
		strings.Replace(msg, "private", "group", 1), strings.Replace(msg, cmd, cmd+" argument", 1),
	} {
		if ValidUpdate([]byte(bad), 4) {
			t.Fatal("invalid via-bot command admitted")
		}
	}
	cb := strings.Replace(string(fixtureUpdate(13, 23, "", "d_viHfk-bq_4DcG_-DDOe1Fg")), `"text":"Huetix"`, `"rich_message":{"blocks":[{"type":"paragraph","text":"hello"}]}`, 1)
	n, ok := MinimalUpdate([]byte(cb), 4)
	if !ok || !ValidUpdate(n, 4) || ValidUpdate([]byte(cb), 5) || strings.Contains(string(n), "hello") {
		t.Fatal("rich call not restricted to the bound bot")
	}
}
