package screen

import (
	"os"
	"strings"
	"testing"
)

// TestTrustNotSpoofedByDialogText: adhoc answers a trust match with keys,
// so a permission dialog whose preview quotes the trust dialog's text must
// stay a permission prompt (never trust).
func TestTrustNotSpoofedByDialogText(t *testing.T) {
	b, err := os.ReadFile("../../testdata/fixtures/identity/screen-permission-prompt-bash.txt")
	if err != nil {
		t.Fatal(err)
	}
	perm := string(b)
	desc := " Count to 10 with 2-second pauses"
	if !strings.Contains(perm, desc) {
		t.Fatal("fixture changed: description line missing")
	}
	for name, quote := range map[string]string{
		"diff line":          ` 751 -   screenHas("❯ Yes, I trust this folder")`,
		"grep command":       ` grep -n "Yes, I trust this folder" README.md`,
		"quoted options":     " Quick safety check\n ❯ No, exit\n   Yes, I trust this folder",
		"heading and phrase": " Quick safety check: Yes, I trust this folder",
	} {
		t.Run(name, func(t *testing.T) {
			m, ok := Detect(strings.Replace(perm, desc, quote, 1))
			if !ok || m.Kind != KindPermission {
				t.Errorf("Detect = %+v, %v; want permission", m, ok)
			}
		})
	}
	// A dialog showing only a line that quotes the phrase is not trust.
	if m, ok := Detect(" Edit file\n 751 - ❯ Yes, I trust this folder\n ❯ 1. Yes\n   2. No\n Esc to cancel"); ok && m.Kind == KindTrust {
		t.Errorf("quoted phrase detected as trust: %+v", m)
	}
}
