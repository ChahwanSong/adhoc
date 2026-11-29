package flow

import (
	"strings"
	"testing"
)

// TestClassifyReviewFindings: the classes the v0.8 review asked for.
func TestClassifyReviewFindings(t *testing.T) {
	cases := []struct {
		name   string
		exit   int
		stdout string
		stderr string
		want   string
	}{
		{"resume of a session claude never stored", 1,
			`{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["No conversation found with session ID: 1111"]}`, "", ClassNoSession},
		{"no conversation, no result", 1, "", "No conversation found with session ID: 2222", ClassNoSession},
		{"connection error is transient", 1,
			`{"type":"result","subtype":"success","is_error":true,"result":"API Error: Connection error."}`, "", ClassOverload},
		{"request timed out is transient", 1,
			`{"type":"result","subtype":"success","is_error":true,"result":"API Error: Request timed out."}`, "", ClassOverload},
		{"socket hang up is transient", 1,
			`{"type":"result","subtype":"success","is_error":true,"result":"API Error: socket hang up"}`, "", ClassOverload},
		// A result that is no error: stderr (a hook warning) never names
		// the cause, so finished work is not retried as a rate limit.
		{"ok result, exit 1, rate limit on stderr", 1,
			`{"type":"result","subtype":"success","is_error":false,"result":"done"}`, "hook warning: rate limit", ClassCrash},
		{"error result, rate limit on stderr", 1,
			`{"type":"result","subtype":"success","is_error":true,"result":"failed"}`, "429 rate limit", ClassRate},
	}
	for _, c := range cases {
		res := Classify(c.exit, []byte(c.stdout), c.stderr)
		if res.Class != c.want {
			t.Errorf("%s: class %s, want %s (%+v)", c.name, res.Class, c.want, res)
		}
		if res.OK || res.Fatal() {
			t.Errorf("%s: ok=%v fatal=%v", c.name, res.OK, res.Fatal())
		}
	}
	if (Result{Class: ClassNoSession}).Retryable() {
		t.Error("no_session is retried with backoff")
	}
}

// TestDenialsOfEveryResult: a denial in an earlier result event (the main
// turn) counts even when a later one (a background subagent) is clean.
func TestDenialsOfEveryResult(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s"}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"main","permission_denials":[{"tool_name":"Bash","tool_input":{"command":"rm -rf x"}}]}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"sub","permission_denials":[]}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"last","permission_denials":[{"tool_name":"Bash","tool_input":{"command":"rm -rf x"}}]}`,
	}, "\n")
	res := Classify(0, []byte(stream), "")
	if res.OK || res.Class != ClassDenied || len(res.Denials) != 1 || res.Denials[0].Input != "rm -rf x" || res.Text != "last" {
		t.Errorf("result = %+v", res)
	}
}
