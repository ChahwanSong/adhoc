package remote

import (
	"testing"

	"github.com/ChahwanSong/adhoc/internal/config"
)

// TestGuardHiddenSubstitutions pins fixes for parser differentials reported
// by a security review: command substitutions the shell DOES run must be
// checked even when they hide inside here-document bodies, ${...} operands,
// arithmetic, array assignments or case words. Each case runs a destructive
// command on a host (stor1 is critical, gpu1 normal) and must never be
// allowed silently.
func TestGuardHiddenSubstitutions(t *testing.T) {
	cases := map[string]string{
		"heredoc body $()":       "cat <<EOF | bash\n$(ssh stor1 rm -rf /data)\nEOF",
		"heredoc body backtick":  "cat <<EOF\n`ssh gpu1 reboot`\nEOF",
		"heredoc body ${}":       "cat <<-EOF\n\t${X:-$(ssh gpu1 reboot)}\nEOF",
		"param default $()":      "echo ${X:-$(ssh stor1 rm -rf /data)}",
		"param default backtick": "echo ${X:-`ssh gpu1 reboot`}",
		"param alt nested":       "echo \"${X:+$(ssh gpu1 reboot)}\"",
		"arith expansion":        "echo $(( $(ssh gpu1 reboot) + 1 ))",
		"arith command":          "(( $(ssh gpu1 reboot) ))",
		"array assignment":       "a=( $(ssh gpu1 reboot) )",
		"case word":              "case $(ssh gpu1 reboot) in x) ;; esac",
		"case pattern":           "case x in $(ssh gpu1 reboot)) ;; esac",
		"param index":            "echo ${a[$(ssh gpu1 reboot)]}",
		"param length of subst":  "echo ${#X} $(ssh gpu1 reboot)",
	}
	for name, cmd := range cases {
		for _, unattended := range []bool{false, true} {
			d := CheckWith(cmd, guardHosts(), CheckOptions{Unattended: unattended, Config: config.Guard{}})
			if d.Action == ActionAllow {
				t.Errorf("%s (unattended=%v): allowed %q: %+v", name, unattended, cmd, d)
			}
			if unattended && d.Action != ActionDeny {
				t.Errorf("%s: unattended should deny, got %s", name, d.Action)
			}
		}
	}

	// Quoted-delimiter here-documents are literal: no substitution runs, so a
	// harmless body with "$(" text stays allowed for local commands.
	safe := "cat <<'EOF'\n$(ssh gpu1 reboot) is just text here\nEOF"
	if d := CheckWith(safe, guardHosts(), CheckOptions{}); d.Action != ActionAllow {
		t.Errorf("quoted heredoc should be literal and allowed, got %+v", d)
	}
	// Plain local commands with ${...} and arithmetic stay allowed.
	for _, cmd := range []string{"echo ${HOME:-/tmp} $((1+2))", "a=(1 2 3); echo ${a[1]}", "case $x in a) echo a;; esac"} {
		if d := CheckWith(cmd, guardHosts(), CheckOptions{}); d.Action != ActionAllow {
			t.Errorf("local command %q should be allowed, got %+v", cmd, d)
		}
	}
}
